package index

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
	"koifind/internal/config"
	"koifind/internal/logging"
)

const (
	ServiceName     = "KoiFindService"
	ServicePipeName = `\\.\pipe\KoiFindIndexV1`

	pipeAccessDuplex       = 0x00000003
	pipeTypeByte           = 0x00000000
	pipeReadmodeByte       = 0x00000000
	pipeWait               = 0x00000000
	pipeUnlimitedInstances = 255
	sddlRevision1          = 1

	msgSnapshot byte = 1
	msgHeartbeat byte = 2
)

var (
	modAdvapi32                  = windows.NewLazySystemDLL("advapi32.dll")
	procConvertStringSDToSD      = modAdvapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procCreateNamedPipe          = modKernel32.NewProc("CreateNamedPipeW")
	procConnectNamedPipe         = modKernel32.NewProc("ConnectNamedPipe")
	procDisconnectNamedPipe      = modKernel32.NewProc("DisconnectNamedPipe")
	procWaitNamedPipe            = modKernel32.NewProc("WaitNamedPipeW")
)

// ServiceStatus returns whether KoiFindService is installed and running.
func ServiceStatus() (installed bool, running bool) {
	m, err := mgr.Connect()
	if err != nil {
		return false, false
	}
	defer m.Disconnect()

	s, err := m.OpenService(ServiceName)
	if err != nil {
		return false, false
	}
	defer s.Close()

	st, err := s.Query()
	if err != nil {
		return true, false
	}
	return true, st.State == svc.Running
}

// InstallService registers and starts KoiFindService (requires Administrator privileges).
func InstallService(exePath string) error {
	if exePath == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return err
		}
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect SCM: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(ServiceName)
	if err == nil {
		// Service already exists: ensure it's started.
		defer s.Close()
		st, qErr := s.Query()
		if qErr == nil && st.State == svc.Stopped {
			_ = s.Start()
		}
		return nil
	}

	s, err = m.CreateService(
		ServiceName,
		exePath,
		mgr.Config{
			DisplayName:      "KoiFind Instant NTFS Index Service",
			Description:      "Provides fast, low-overhead NTFS MFT & USN Journal indexing for KoiFind.",
			StartType:        mgr.StartAutomatic,
			ServiceStartName: "LocalSystem",
		},
		"--service",
	)
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}
	defer s.Close()

	if err := s.Start(); err != nil {
		return fmt.Errorf("start service: %w", err)
	}
	return nil
}

// UninstallService stops and deletes KoiFindService (requires Administrator privileges).
func UninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect SCM: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(ServiceName)
	if err != nil {
		return nil
	}
	defer s.Close()

	_, _ = s.Control(svc.Stop)
	for i := 0; i < 10; i++ {
		st, qErr := s.Query()
		if qErr != nil || st.State == svc.Stopped {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	return s.Delete()
}

type koiFindSvc struct{}

// RunService executes the Windows Service lifecycle when launched with --service.
func RunService() error {
	_ = logging.Init(false)
	defer logging.Close()
	logging.Info("KoiFindService starting")
	return svc.Run(ServiceName, &koiFindSvc{})
}

func (k *koiFindSvc) Execute(args []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cfg := config.DefaultConfig()
	vols := make([]*VolumeIndex, 0, len(cfg.Drives))
	for _, d := range cfg.Drives {
		vols = append(vols, NewVolumeIndex(d))
	}

	var versionMu sync.Mutex
	var version uint64 = 1
	notifyClients := make(chan struct{}, 8)
	bumpVersion := func() {
		versionMu.Lock()
		version++
		versionMu.Unlock()
		select {
		case notifyClients <- struct{}{}:
		default:
		}
	}

	opts := WalkOptions{
		ExcludeDirs:   cfg.ExcludeDirs,
		IncludeHidden: cfg.IncludeHidden,
		IncludeSystem: cfg.IncludeSystem,
	}

	for _, vol := range vols {
		v := vol
		logging.SafeGo("svc-ntfs-"+v.Drive, func() {
			if err := EnumerateNTFS(ctx, v, opts); err != nil {
				logging.Warn("service EnumerateNTFS %s failed, falling back to walker: %v", v.Drive, err)
				_ = WalkVolume(ctx, v, opts)
				_ = WatchVolume(ctx, v, opts, bumpVersion)
			} else {
				_ = StartUSNTailer(ctx, v, opts, bumpVersion)
			}
			bumpVersion()
		})
	}

	// Pipe server loop
	logging.SafeGo("svc-pipe-server", func() {
		runServicePipeServer(ctx, vols, &versionMu, &version, notifyClients)
	})

	changes <- svc.Status{State: svc.Running, Accepts: accepted}
	logging.Info("KoiFindService running")

	for c := range r {
		switch c.Cmd {
		case svc.Interrogate:
			changes <- c.CurrentStatus
		case svc.Stop, svc.Shutdown:
			changes <- svc.Status{State: svc.StopPending}
			cancel()
			return false, 0
		}
	}
	return false, 0
}

func runServicePipeServer(ctx context.Context, vols []*VolumeIndex, verMu *sync.Mutex, ver *uint64, notify <-chan struct{}) {
	for ctx.Err() == nil {
		pipeHandle, err := createSecurityNamedPipe(ServicePipeName)
		if err != nil {
			logging.Error("create pipe error: %v", err)
			time.Sleep(1 * time.Second)
			continue
		}
		if !connectNamedPipe(pipeHandle) {
			_ = windows.CloseHandle(pipeHandle)
			continue
		}
		logging.SafeGo("svc-pipe-client", func() {
			defer func() {
				procDisconnectNamedPipe.Call(uintptr(pipeHandle))
				_ = windows.CloseHandle(pipeHandle)
			}()
			servePipeClient(ctx, pipeHandle, vols, verMu, ver, notify)
		})
	}
}

func servePipeClient(ctx context.Context, h windows.Handle, vols []*VolumeIndex, verMu *sync.Mutex, ver *uint64, notify <-chan struct{}) {
	f := os.NewFile(uintptr(h), ServicePipeName)
	defer f.Close()

	sendSnap := func() error {
		bw := bufio.NewWriterSize(f, 256*1024)
		if err := bw.WriteByte(msgSnapshot); err != nil {
			return err
		}
		if err := binary.Write(bw, binary.LittleEndian, uint32(len(vols))); err != nil {
			return err
		}
		for _, vol := range vols {
			vol.mu.RLock()
			err := writeVolumeBinary(bw, vol)
			vol.mu.RUnlock()
			if err != nil {
				return err
			}
		}
		return bw.Flush()
	}

	if err := sendSnap(); err != nil {
		return
	}

	verMu.Lock()
	lastSent := *ver
	verMu.Unlock()

	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-notify:
			verMu.Lock()
			cur := *ver
			verMu.Unlock()
			if cur != lastSent {
				if err := sendSnap(); err != nil {
					return
				}
				lastSent = cur
			}
		case <-ticker.C:
			verMu.Lock()
			cur := *ver
			verMu.Unlock()
			if cur != lastSent {
				if err := sendSnap(); err != nil {
					return
				}
				lastSent = cur
				continue
			}
			if _, err := f.Write([]byte{msgHeartbeat}); err != nil {
				return
			}
		}
	}
}

func createSecurityNamedPipe(name string) (windows.Handle, error) {
	// Allow LocalSystem (SY), Builtin Admins (BA), and Authenticated Users (AU).
	sddl, _ := windows.UTF16PtrFromString("D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;AU)")
	var sdPtr uintptr
	r0, _, err := procConvertStringSDToSD.Call(
		uintptr(unsafe.Pointer(sddl)),
		uintptr(sddlRevision1),
		uintptr(unsafe.Pointer(&sdPtr)),
		0,
	)
	if r0 == 0 {
		return windows.InvalidHandle, err
	}
	defer windows.LocalFree(windows.Handle(sdPtr))

	sa := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: (*windows.SECURITY_DESCRIPTOR)(unsafe.Pointer(sdPtr)),
		InheritHandle:      0,
	}

	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return windows.InvalidHandle, err
	}
	h, _, e1 := procCreateNamedPipe.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(pipeAccessDuplex),
		uintptr(pipeTypeByte|pipeReadmodeByte|pipeWait),
		uintptr(pipeUnlimitedInstances),
		256*1024,
		64*1024,
		0,
		uintptr(unsafe.Pointer(&sa)),
	)
	handle := windows.Handle(h)
	if handle == windows.InvalidHandle || handle == 0 {
		return windows.InvalidHandle, e1
	}
	return handle, nil
}

func connectNamedPipe(h windows.Handle) bool {
	r0, _, err := procConnectNamedPipe.Call(uintptr(h), 0)
	if r0 != 0 {
		return true
	}
	return errors.Is(err, windows.ERROR_PIPE_CONNECTED)
}

// connectServicePipe attempts to open the running KoiFindService pipe.
func connectServicePipe() (*os.File, error) {
	namePtr, err := windows.UTF16PtrFromString(ServicePipeName)
	if err != nil {
		return nil, err
	}
	r0, _, _ := procWaitNamedPipe.Call(uintptr(unsafe.Pointer(namePtr)), 400)
	if r0 == 0 {
		return nil, errors.New("service pipe unavailable")
	}
	h, err := windows.CreateFile(
		namePtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), ServicePipeName), nil
}

func readServiceSnapshot(br *bufio.Reader) ([]*VolumeIndex, bool, error) {
	msgType, err := br.ReadByte()
	if err != nil {
		return nil, false, err
	}
	if msgType == msgHeartbeat {
		return nil, false, nil
	}
	if msgType != msgSnapshot {
		return nil, false, errors.New("unexpected pipe message type")
	}
	var count uint32
	if err := binary.Read(br, binary.LittleEndian, &count); err != nil {
		return nil, false, err
	}
	if count > 64 {
		return nil, false, io.ErrUnexpectedEOF
	}
	vols := make([]*VolumeIndex, 0, count)
	for i := uint32(0); i < count; i++ {
		v, err := readVolumeBinary(br)
		if err != nil {
			return nil, false, err
		}
		v.Source = "ntfs-service"
		vols = append(vols, v)
	}
	return vols, true, nil
}
