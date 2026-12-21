package win32

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	swShowNormal       = 1
	seeMaskInvokeIDList = 0x0000000C
)

type shellExecuteInfoW struct {
	CbSize       uint32
	FMask        uint32
	Hwnd         windows.Handle
	LpVerb       *uint16
	LpFile       *uint16
	LpParameters *uint16
	LpDirectory  *uint16
	NShow        int32
	HInstApp     windows.Handle
	LpIDList     uintptr
	LpClass      *uint16
	HkeyClass    windows.Handle
	DwHotKey     uint32
	HMonitor     windows.Handle
	HProcess     windows.Handle
}

var (
	procShellExecuteW   = modShell32.NewProc("ShellExecuteW")
	procShellExecuteExW = modShell32.NewProc("ShellExecuteExW")
)

// OpenFile opens path with its default Windows Shell handler.
func OpenFile(path string) error {
	cleaned := filepath.Clean(path)
	dir := filepath.Dir(cleaned)
	verbPtr, _ := windows.UTF16PtrFromString("open")
	filePtr, err := windows.UTF16PtrFromString(cleaned)
	if err != nil {
		return err
	}
	dirPtr, _ := windows.UTF16PtrFromString(dir)

	r, _, e1 := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		0,
		uintptr(unsafe.Pointer(dirPtr)),
		uintptr(swShowNormal),
	)
	if r <= 32 {
		if e1 != nil && e1 != windows.ERROR_SUCCESS {
			return e1
		}
		return fmt.Errorf("ShellExecuteW failed with code %d", r)
	}
	return nil
}

// RevealInExplorer opens Windows Explorer highlighting path.
func RevealInExplorer(path string) error {
	cleaned := filepath.Clean(path)
	// If it's a drive root like C:\, open directly.
	if len(cleaned) <= 3 && strings.HasSuffix(cleaned, `\`) {
		cmd := exec.Command("explorer.exe", cleaned)
		return cmd.Start()
	}
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: fmt.Sprintf(`explorer.exe /select,"%s"`, cleaned),
	}
	return cmd.Start()
}

// OpenTerminal opens Windows Terminal (or PowerShell fallback) in dir.
func OpenTerminal(dir string) error {
	cleaned := filepath.Clean(dir)
	info, err := os.Stat(cleaned)
	if err == nil && !info.IsDir() {
		cleaned = filepath.Dir(cleaned)
	}
	if wtPath, err := exec.LookPath("wt.exe"); err == nil {
		cmd := exec.Command(wtPath, "-d", cleaned)
		return cmd.Start()
	}
	cmd := exec.Command("powershell.exe", "-NoExit", "-Command", fmt.Sprintf("Set-Location -LiteralPath '%s'", strings.ReplaceAll(cleaned, "'", "''")))
	return cmd.Start()
}

// ShowProperties displays the Windows File Properties dialog for path.
func ShowProperties(path string) error {
	cleaned := filepath.Clean(path)
	verbPtr, _ := windows.UTF16PtrFromString("properties")
	filePtr, err := windows.UTF16PtrFromString(cleaned)
	if err != nil {
		return err
	}
	sei := shellExecuteInfoW{
		CbSize: uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		FMask:  seeMaskInvokeIDList,
		LpVerb: verbPtr,
		LpFile: filePtr,
		NShow:  swShowNormal,
	}
	r, _, e1 := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r == 0 {
		return e1
	}
	return nil
}

const runRegKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runRegValueName = "KoiFind"

// SetAutoStart enables or disables HKCU Run autostart for KoiFind.
func SetAutoStart(enable bool, exePath string) error {
	if exePath == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return err
		}
	}
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if !enable {
		err := k.DeleteValue(runRegValueName)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	return k.SetStringValue(runRegValueName, fmt.Sprintf(`"%s" --start-hidden`, exePath))
}

// IsAutoStartEnabled reports whether KoiFind is configured to launch at Windows logon.
func IsAutoStartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetStringValue(runRegValueName)
	return err == nil && val != ""
}

// IsSystemDarkTheme reports whether Windows apps are configured to use Dark Mode.
func IsSystemDarkTheme() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetIntegerValue("AppsUseLightTheme")
	return err == nil && val == 0
}

// RunElevatedAndWait launches the current executable with UAC elevation ("runas") and waits for completion.
func RunElevatedAndWait(args string) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	verbPtr, _ := windows.UTF16PtrFromString("runas")
	filePtr, err := windows.UTF16PtrFromString(exePath)
	if err != nil {
		return err
	}
	argsPtr, _ := windows.UTF16PtrFromString(args)

	const seeMaskNoCloseProcess = 0x00000040
	sei := shellExecuteInfoW{
		CbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		FMask:        seeMaskNoCloseProcess,
		LpVerb:       verbPtr,
		LpFile:       filePtr,
		LpParameters: argsPtr,
		NShow:        0, // SW_HIDE
	}
	r, _, e1 := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r == 0 {
		return e1
	}
	if sei.HProcess != 0 {
		defer windows.CloseHandle(sei.HProcess)
		_, _ = windows.WaitForSingleObject(sei.HProcess, 15000)
	}
	return nil
}
