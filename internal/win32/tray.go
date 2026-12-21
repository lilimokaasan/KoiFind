package win32

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	wmLButtonUp = 0x0202
	wmRButtonUp = 0x0205

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	mfChecked   = 0x00000008

	tpmRightAlign   = 0x0008
	tpmBottomAlign  = 0x0020
	tpmReturnCmd    = 0x0100
	tpmLeftButton   = 0x0000
)

const (
	trayCmdOpen = 1001 + iota
	trayCmdPaste
	trayCmdRebuild
	trayCmdSettings
	trayCmdCheckUpdates
	trayCmdAutoStart
	trayCmdQuit
)

type notifyIconDataW struct {
	CbSize           uint32
	Hwnd             windows.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UTimeoutVersion  uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

var (
	procShellNotifyIconW     = modShell32.NewProc("Shell_NotifyIconW")
	procCreatePopupMenu      = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW          = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu       = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu          = modUser32.NewProc("DestroyMenu")
	procGetCursorPos         = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow  = modUser32.NewProc("SetForegroundWindow")
)

// TrayCallbacks wires tray menu actions back to the application.
type TrayCallbacks struct {
	OnToggle       func()
	OnPaste        func()
	OnRebuild      func()
	OnSettings     func()
	OnCheckUpdates func()
	OnAutoStart    func(next bool)
	IsAutoStart    func() bool
	OnQuit         func()
}

// Tray manages the Win32 notification area icon and popup menu.
type Tray struct {
	hwnd        windows.Handle
	hIcon       windows.Handle
	cbMsg       uint32
	menuOpen    bool
	callbacks   TrayCallbacks
}

// NewTray registers the system tray icon on hwnd.
func NewTray(hwnd windows.Handle, cbMsg uint32, callbacks TrayCallbacks) *Tray {
	hIcon := CreateSakuraHICON(32)
	t := &Tray{
		hwnd:      hwnd,
		hIcon:     hIcon,
		cbMsg:     cbMsg,
		callbacks: callbacks,
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = hwnd
	nid.UID = 1
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = cbMsg
	nid.HIcon = hIcon
	tip, _ := windows.UTF16FromString("KoiFind — Double-Tap Ctrl to Search")
	copy(nid.SzTip[:], tip)

	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	return t
}

// HandleMessage processes WM_KOIFIND_TRAY messages from WndProc.
func (t *Tray) HandleMessage(lParam uintptr) {
	if t == nil {
		return
	}
	msg := uint32(lParam & 0xFFFF)
	switch msg {
	case wmLButtonUp:
		if t.callbacks.OnToggle != nil {
			t.callbacks.OnToggle()
		}
	case wmRButtonUp:
		t.showContextMenu()
	}
}

func (t *Tray) showContextMenu() {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	appendStr := func(flags uint32, id uintptr, label string) {
		p, _ := windows.UTF16PtrFromString(label)
		procAppendMenuW.Call(hMenu, uintptr(flags), id, uintptr(unsafe.Pointer(p)))
	}

	appendStr(mfString, trayCmdOpen, "Open KoiFind (Ctrl × 2)")
	appendStr(mfString, trayCmdPaste, "Locate File from Clipboard")
	appendStr(mfSeparator, 0, "")
	appendStr(mfString, trayCmdRebuild, "Rebuild File Index")
	appendStr(mfString, trayCmdSettings, "Settings")
	appendStr(mfString, trayCmdCheckUpdates, "Check for Updates")

	autoFlags := uint32(mfString)
	autoOn := false
	if t.callbacks.IsAutoStart != nil && t.callbacks.IsAutoStart() {
		autoFlags |= mfChecked
		autoOn = true
	}
	appendStr(autoFlags, trayCmdAutoStart, "Start with Windows")
	appendStr(mfSeparator, 0, "")
	appendStr(mfString, trayCmdQuit, "Quit KoiFind")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	t.menuOpen = true
	defer func() { t.menuOpen = false }()

	procSetForegroundWindow.Call(uintptr(t.hwnd))
	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		uintptr(tpmRightAlign|tpmBottomAlign|tpmReturnCmd|tpmLeftButton),
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		uintptr(t.hwnd),
		0,
	)
	procPostMessageW.Call(uintptr(t.hwnd), 0, 0, 0) // WM_NULL per MSDN

	switch cmd {
	case trayCmdOpen:
		if t.callbacks.OnToggle != nil {
			t.callbacks.OnToggle()
		}
	case trayCmdPaste:
		if t.callbacks.OnPaste != nil {
			t.callbacks.OnPaste()
		}
	case trayCmdRebuild:
		if t.callbacks.OnRebuild != nil {
			t.callbacks.OnRebuild()
		}
	case trayCmdSettings:
		if t.callbacks.OnSettings != nil {
			t.callbacks.OnSettings()
		}
	case trayCmdCheckUpdates:
		if t.callbacks.OnCheckUpdates != nil {
			t.callbacks.OnCheckUpdates()
		}
	case trayCmdAutoStart:
		if t.callbacks.OnAutoStart != nil {
			t.callbacks.OnAutoStart(!autoOn)
		}
	case trayCmdQuit:
		if t.callbacks.OnQuit != nil {
			t.callbacks.OnQuit()
		}
	}
}

// Destroy removes the tray icon and destroys its HICON.
func (t *Tray) Destroy() {
	if t == nil {
		return
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.Hwnd = t.hwnd
	nid.UID = 1
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	if t.hIcon != 0 {
		procDestroyIcon.Call(uintptr(t.hIcon))
		t.hIcon = 0
	}
}
