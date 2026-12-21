package win32

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	singleInstanceMutexName = `Local\KoiFind_SingleInstance_v1`
	mainWindowClassName     = "KoiFindMainWindowClass"
)

var procFindWindowW = modUser32.NewProc("FindWindowW")

// SingleInstanceGuard ensures only one GUI instance of KoiFind runs per user session.
type SingleInstanceGuard struct {
	mutex windows.Handle
}

// AcquireSingleInstance creates or opens the named mutex.
// If already running, it signals the existing window to show and returns acquired=false.
func AcquireSingleInstance() (*SingleInstanceGuard, bool, error) {
	namePtr, err := windows.UTF16PtrFromString(singleInstanceMutexName)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateMutex(nil, false, namePtr)
	if err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return nil, false, err
	}
	if err == windows.ERROR_ALREADY_EXISTS {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		clsPtr, _ := windows.UTF16PtrFromString(mainWindowClassName)
		hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(clsPtr)), 0)
		if hwnd != 0 {
			procPostMessageW.Call(hwnd, wmKoiFindShow, 0, 0)
		}
		return nil, false, nil
	}
	return &SingleInstanceGuard{mutex: h}, true, nil
}

// Release frees the single-instance mutex.
func (g *SingleInstanceGuard) Release() {
	if g != nil && g.mutex != 0 {
		_ = windows.CloseHandle(g.mutex)
		g.mutex = 0
	}
}
