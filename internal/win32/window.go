package win32

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"koifind/internal/logging"
)

const (
	wsPopup        = 0x80000000
	wsClipChildren = 0x02000000
	wsExTopmost    = 0x00000008
	wsExToolWindow = 0x00000080
	wsExLayered    = 0x00080000

	gwlStyle   = ^uintptr(15) // -16
	gwlExStyle = ^uintptr(19) // -20
	lwaAlpha   = 0x00000002

	gaRootOwner = 3

	wmDestroy     = 0x0002
	wmMove        = 0x0003
	wmSize        = 0x0005
	wmActivate    = 0x0006
	wmClose       = 0x0010
	wmQuit        = 0x0012
	wmEraseBkgnd  = 0x0014
	wmNCLButtonDn = 0x00A1
	wmTimer       = 0x0113
	wmDpiChanged  = 0x02E0
	wmApp         = 0x8000

	timerIDAnim      = 1
	animTickMs       = 10
	animShowDuration = 200 * time.Millisecond
	animHideDuration = 160 * time.Millisecond

	wmKoiFindShow      = wmApp + 10
	wmKoiFindToggle    = wmApp + 11
	wmKoiFindExec      = wmApp + 12
	wmKoiFindMouseDown = wmApp + 13
	wmKoiFindTray      = wmApp + 20

	waInactive = 0
	htCaption  = 2

	swHide = 0
	swShow = 5

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010
	swpFrameChg   = 0x0020
	hwndTopmost   = ^uintptr(0) // (HWND)-1

	monitorDefaultToNearest = 2

	dwmwaTransitionsForceDisabled = 3
	dwmwaUseImmersiveDarkMode     = 20
	dwmwaWindowCornerPreference   = 33
	dwmwcpRound                   = 2
	dwmwaBorderColor              = 34
	dwmwaSystemBackdropType       = 38
	dwmsbtNone                  = 1
	dwmsbtTransientWindow       = 3 // Acrylic

	dpiAwarenessPerMonitorV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
	coinitApartmentThreaded  = 0x2

	idcArrow = 32512
)

type point struct {
	X int32
	Y int32
}

type rect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winMsg struct {
	Hwnd    windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     windows.Handle
	HIcon         windows.Handle
	HCursor       windows.Handle
	HbrBackground windows.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       windows.Handle
}

type monitorInfo struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
}

type dwmMargins struct {
	CxLeftWidth    int32
	CxRightWidth   int32
	CyTopHeight    int32
	CyBottomHeight int32
}

var (
	modDwmapi = windows.NewLazySystemDLL("dwmapi.dll")
	modOle32  = windows.NewLazySystemDLL("ole32.dll")

	procRegisterClassExW              = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW               = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW                = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow                 = modUser32.NewProc("DestroyWindow")
	procShowWindow                    = modUser32.NewProc("ShowWindow")
	procIsWindowVisible               = modUser32.NewProc("IsWindowVisible")
	procSetWindowPos                  = modUser32.NewProc("SetWindowPos")
	procGetWindowRect                 = modUser32.NewProc("GetWindowRect")
	procGetMessageW                   = modUser32.NewProc("GetMessageW")
	procTranslateMessage              = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW              = modUser32.NewProc("DispatchMessageW")
	procPostMessageW                  = modUser32.NewProc("PostMessageW")
	procSendMessageW                  = modUser32.NewProc("SendMessageW")
	procPostQuitMessage               = modUser32.NewProc("PostQuitMessage")
	procLoadCursorW                   = modUser32.NewProc("LoadCursorW")
	procGetForegroundWindow           = modUser32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId      = modUser32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput             = modUser32.NewProc("AttachThreadInput")
	procBringWindowToTop              = modUser32.NewProc("BringWindowToTop")
	procReleaseCapture                = modUser32.NewProc("ReleaseCapture")
	procMonitorFromPoint              = modUser32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW               = modUser32.NewProc("GetMonitorInfoW")
	procGetDpiForWindow               = modUser32.NewProc("GetDpiForWindow")
	procSetProcessDpiAwarenessContext = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procGetClassNameW                 = modUser32.NewProc("GetClassNameW")
	procIsChild                       = modUser32.NewProc("IsChild")
	procInvalidateRect                = modUser32.NewProc("InvalidateRect")
	procGetWindowLongPtrW             = modUser32.NewProc("GetWindowLongPtrW")
	procSetWindowLongPtrW             = modUser32.NewProc("SetWindowLongPtrW")
	procSetLayeredWindowAttributes    = modUser32.NewProc("SetLayeredWindowAttributes")
	procSetTimer                      = modUser32.NewProc("SetTimer")
	procKillTimer                     = modUser32.NewProc("KillTimer")
	procWindowFromPoint               = modUser32.NewProc("WindowFromPoint")
	procGetAncestor                   = modUser32.NewProc("GetAncestor")
	procIsWindow                      = modUser32.NewProc("IsWindow")

	procDwmSetWindowAttribute       = modDwmapi.NewProc("DwmSetWindowAttribute")
	procDwmExtendFrameIntoClientArea = modDwmapi.NewProc("DwmExtendFrameIntoClientArea")

	procCoInitializeEx = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize = modOle32.NewProc("CoUninitialize")
)

// WindowOptions configures the native KoiFind floating window.
type WindowOptions struct {
	URL         string
	Debug       bool
	StartHidden bool
	Pinned      bool
	Acrylic     bool
	Theme       string
	Tray        TrayCallbacks
}

type animMode int

const (
	animIdle animMode = iota
	animShowing
	animHiding
)

// AppWindow hosts the Win32 frameless floating window, WebView2, tray icon, and UI dispatch queue.
type AppWindow struct {
	hwnd           windows.Handle
	hIcon          windows.Handle
	webview        *WebViewHost
	tray           *Tray
	opts           WindowOptions
	logicalW       int
	logicalH       int
	userDragged    bool
	visible        bool
	acrylicActive  bool
	ownPID         uint32
	shownAt        time.Time
	prevFgHwnd     windows.Handle
	animState      animMode
	animStartAt    time.Time
	animStartAlpha float64
	animCurAlpha   float64
	animStartY     int32
	animTargetY    int32
	animCurY       int32
	baseX          int32
	baseY          int32
	layeredActive  bool

	execMu    sync.Mutex
	execQueue []func()
}

var (
	globalAppWinMu sync.Mutex
	globalAppWin   *AppWindow
)

// RunWindow creates the native Win32 window, embeds WebView2, installs tray, and pumps the Win32 message loop.
// This must be called on the main goroutine.
func RunWindow(opts WindowOptions, onCreated func(*AppWindow)) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	procSetProcessDpiAwarenessContext.Call(dpiAwarenessPerMonitorV2)
	procCoInitializeEx.Call(0, coinitApartmentThreaded)
	defer procCoUninitialize.Call()

	hInst, _, _ := modKernel.NewProc("GetModuleHandleW").Call(0)
	hCursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	hIcon := CreateSakuraHICON(32)

	clsName, _ := windows.UTF16PtrFromString(mainWindowClassName)
	wndProc := syscall.NewCallback(appWndProc)

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   wndProc,
		HInstance:     windows.Handle(hInst),
		HIcon:         hIcon,
		HIconSm:       hIcon,
		HCursor:       windows.Handle(hCursor),
		LpszClassName: clsName,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	win := &AppWindow{
		hIcon:    hIcon,
		opts:     opts,
		logicalW: 760,
		logicalH: 184,
		ownPID:   windows.GetCurrentProcessId(),
	}
	globalAppWinMu.Lock()
	globalAppWin = win
	globalAppWinMu.Unlock()

	titlePtr, _ := windows.UTF16PtrFromString("KoiFind")
	hwndRaw, _, err := procCreateWindowExW.Call(
		uintptr(wsExTopmost|wsExToolWindow),
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(titlePtr)),
		uintptr(wsPopup|wsClipChildren),
		0, 0, 760, 184,
		0, 0,
		hInst,
		0,
	)
	if hwndRaw == 0 {
		return err
	}
	win.hwnd = windows.Handle(hwndRaw)
	win.applyDWMStyle()
	win.positionOnCursorMonitor(true)

	win.tray = NewTray(win.hwnd, wmKoiFindTray, opts.Tray)

	onReady := func() {
		win.applyBackdropToWebView()
		if !win.opts.StartHidden {
			win.showAndFocus("startup")
		}
	}

	wv, wvErr := newWebViewHost(
		win.hwnd,
		opts.URL,
		opts.Debug,
		func(paths []string) {
			if win.webview != nil {
				win.webview.EvalDropPaths(paths)
			}
		},
		func() {
			if win.webview != nil {
				win.webview.Eval("window.__koifindOnEscape && window.__koifindOnEscape();")
			}
		},
		onReady,
	)
	if wvErr != nil {
		return wvErr
	}
	win.webview = wv
	win.applyBackdropToWebView()
	wv.Navigate()

	if onCreated != nil {
		onCreated(win)
	}

	if !opts.StartHidden {
		// Safety net: ensure window becomes visible within 1.5s even if NavigationCompleted is delayed.
		time.AfterFunc(1500*time.Millisecond, func() {
			win.RunOnUI(func() {
				if !win.visible {
					win.showAndFocus("startup")
				}
			})
		})
	}

	var msg winMsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	win.cleanup()
	return nil
}

func appWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	globalAppWinMu.Lock()
	win := globalAppWin
	globalAppWinMu.Unlock()

	if win == nil || windows.Handle(hwnd) != win.hwnd {
		r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return r
	}

	switch msg {
	case wmKoiFindExec:
		win.drainExecQueue()
		return 0

	case wmKoiFindShow:
		win.ShowAndFocus()
		return 0

	case wmKoiFindToggle:
		win.Toggle()
		return 0

	case wmKoiFindMouseDown:
		win.handleGlobalMouseDown(int32(uint32(wParam)), int32(uint32(lParam)))
		return 0

	case wmKoiFindTray:
		if win.tray != nil {
			win.tray.HandleMessage(lParam)
		}
		return 0

	case wmSize:
		if win.webview != nil {
			win.webview.Resize()
		}
		return 0

	case wmMove:
		if win.webview != nil {
			win.webview.NotifyParentPositionChanged()
		}
		return 0

	case wmDpiChanged:
		if lParam != 0 {
			suggested := (*rect)(unsafe.Pointer(lParam))
			procSetWindowPos.Call(
				uintptr(win.hwnd),
				0,
				uintptr(suggested.Left),
				uintptr(suggested.Top),
				uintptr(suggested.Right-suggested.Left),
				uintptr(suggested.Bottom-suggested.Top),
				uintptr(swpNoZOrder|swpNoActivate),
			)
		}
		return 0

	case wmTimer:
		if wParam == timerIDAnim {
			win.stepAnimation()
		}
		return 0

	case wmEraseBkgnd:
		return 1

	case wmActivate:
		low := uint16(wParam & 0xFFFF)
		if low == waInactive {
			trayBusy := win.tray != nil && win.tray.menuOpen
			inGrace := !win.shownAt.IsZero() && time.Since(win.shownAt) < 220*time.Millisecond
			nextHwnd := windows.Handle(lParam)
			if win.visible && !win.opts.Pinned && !trayBusy && !inGrace && win.animState != animHiding && !shouldKeepOpenForWindow(win.hwnd, nextHwnd, win.ownPID) {
				logging.Info("Hiding window on WA_INACTIVE (nextHwnd=0x%X class=%q)", uintptr(nextHwnd), windowClassName(nextHwnd))
				win.Hide()
			}
		}
		return 0

	case wmClose:
		// Hide on accidental Alt+F4 unless Quit() explicitly destroyed the window.
		win.Hide()
		return 0

	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

// RunOnUI schedules fn to run safely on the Win32/WebView2 UI thread.
func (w *AppWindow) RunOnUI(fn func()) {
	if w == nil || w.hwnd == 0 || fn == nil {
		return
	}
	w.execMu.Lock()
	w.execQueue = append(w.execQueue, fn)
	w.execMu.Unlock()
	procPostMessageW.Call(uintptr(w.hwnd), wmKoiFindExec, 0, 0)
}

// PostToggle safely queues a Toggle from any background goroutine (such as WH_KEYBOARD_LL).
func (w *AppWindow) PostToggle() {
	if w == nil || w.hwnd == 0 {
		return
	}
	procPostMessageW.Call(uintptr(w.hwnd), wmKoiFindToggle, 0, 0)
}

// PostShow safely queues ShowAndFocus from any background goroutine.
func (w *AppWindow) PostShow() {
	if w == nil || w.hwnd == 0 {
		return
	}
	procPostMessageW.Call(uintptr(w.hwnd), wmKoiFindShow, 0, 0)
}

// PostMouseDown safely forwards a global mouse-down screen coordinate to the UI thread.
func (w *AppWindow) PostMouseDown(x, y int32) {
	if w == nil || w.hwnd == 0 {
		return
	}
	procPostMessageW.Call(uintptr(w.hwnd), wmKoiFindMouseDown, uintptr(uint32(x)), uintptr(uint32(y)))
}

func (w *AppWindow) drainExecQueue() {
	for {
		w.execMu.Lock()
		if len(w.execQueue) == 0 {
			w.execMu.Unlock()
			return
		}
		batch := w.execQueue
		w.execQueue = nil
		w.execMu.Unlock()

		for _, fn := range batch {
			fn()
		}
	}
}

func (w *AppWindow) dpiScale() float64 {
	if w.hwnd == 0 {
		return 1.0
	}
	dpi, _, _ := procGetDpiForWindow.Call(uintptr(w.hwnd))
	if dpi == 0 {
		return 1.0
	}
	return float64(dpi) / 96.0
}

func themeStyleFor(theme string) (dark bool, borderCol uint32, bgR, bgG, bgB uint8) {
	switch theme {
	case "soft-blue":
		return false, 0x00F0C49D, 244, 249, 255
	case "soft-yellow":
		return false, 0x008AD0EB, 255, 252, 240
	case "soft-mint":
		return false, 0x00C5DB9A, 243, 252, 248
	case "soft-lavender":
		return false, 0x00F2B2C9, 248, 245, 255
	case "sakura-night":
		return true, 0x0066405C, 34, 27, 36
	case "ocean-night":
		return true, 0x0078523B, 23, 29, 41
	default: // "sakura-light"
		return false, 0x00C8A4E8, 255, 247, 251
	}
}

func (w *AppWindow) applyDWMStyle() {
	if w.hwnd == 0 {
		return
	}
	disableTrans := uint32(1)
	procDwmSetWindowAttribute.Call(uintptr(w.hwnd), dwmwaTransitionsForceDisabled, uintptr(unsafe.Pointer(&disableTrans)), 4)

	cornerPref := uint32(dwmwcpRound)
	procDwmSetWindowAttribute.Call(uintptr(w.hwnd), dwmwaWindowCornerPreference, uintptr(unsafe.Pointer(&cornerPref)), 4)

	dark, borderCol, _, _, _ := themeStyleFor(w.opts.Theme)
	immersiveDark := uint32(0)
	if dark {
		immersiveDark = 1
	}
	procDwmSetWindowAttribute.Call(uintptr(w.hwnd), dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&immersiveDark)), 4)

	// COLORREF = 0x00BBGGRR: soft theme-matched border
	procDwmSetWindowAttribute.Call(uintptr(w.hwnd), dwmwaBorderColor, uintptr(unsafe.Pointer(&borderCol)), 4)

	w.acrylicActive = false
	if w.opts.Acrylic {
		margins := dwmMargins{-1, -1, -1, -1}
		hrMargins, _, _ := procDwmExtendFrameIntoClientArea.Call(uintptr(w.hwnd), uintptr(unsafe.Pointer(&margins)))
		backdrop := uint32(dwmsbtTransientWindow)
		hrBackdrop, _, _ := procDwmSetWindowAttribute.Call(uintptr(w.hwnd), dwmwaSystemBackdropType, uintptr(unsafe.Pointer(&backdrop)), 4)
		if hrMargins == 0 && hrBackdrop == 0 {
			w.acrylicActive = true
		} else {
			logging.Warn("DWM Acrylic unavailable on popup (hrMargins=0x%X hrBackdrop=0x%X); using solid sakura glass", hrMargins, hrBackdrop)
			resetMargins := dwmMargins{0, 0, 0, 0}
			procDwmExtendFrameIntoClientArea.Call(uintptr(w.hwnd), uintptr(unsafe.Pointer(&resetMargins)))
			none := uint32(dwmsbtNone)
			procDwmSetWindowAttribute.Call(uintptr(w.hwnd), dwmwaSystemBackdropType, uintptr(unsafe.Pointer(&none)), 4)
		}
	} else {
		margins := dwmMargins{0, 0, 0, 0}
		procDwmExtendFrameIntoClientArea.Call(uintptr(w.hwnd), uintptr(unsafe.Pointer(&margins)))
		backdrop := uint32(dwmsbtNone)
		procDwmSetWindowAttribute.Call(uintptr(w.hwnd), dwmwaSystemBackdropType, uintptr(unsafe.Pointer(&backdrop)), 4)
	}

	procSetWindowPos.Call(uintptr(w.hwnd), 0, 0, 0, 0, 0, uintptr(swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChg))
	procInvalidateRect.Call(uintptr(w.hwnd), 0, 1)
}

func (w *AppWindow) applyBackdropToWebView() {
	if w.webview != nil {
		_, _, r, g, b := themeStyleFor(w.opts.Theme)
		w.webview.SetTransparentBackground(w.acrylicActive, r, g, b)
	}
}

// UpdateAppearance updates Acrylic/Theme settings on the UI thread.
func (w *AppWindow) UpdateAppearance(acrylic bool, theme string, pinned bool) {
	w.opts.Acrylic = acrylic
	w.opts.Theme = theme
	w.opts.Pinned = pinned
	w.applyDWMStyle()
	w.applyBackdropToWebView()
	if w.webview != nil {
		w.webview.Resize()
	}
}

// SetPinned toggles auto-hide on focus loss.
func (w *AppWindow) SetPinned(pinned bool) {
	w.opts.Pinned = pinned
}

// IsVisible reports whether the floating launcher window is currently shown.
func (w *AppWindow) IsVisible() bool {
	return w != nil && w.visible
}

// ResizeHeight resizes the window height in logical DIPs, clamped to [140, 620].
func (w *AppWindow) ResizeHeight(logicalH int) {
	if logicalH < 140 {
		logicalH = 140
	} else if logicalH > 620 {
		logicalH = 620
	}
	w.logicalH = logicalH
	if w.hwnd == 0 {
		return
	}
	scale := w.dpiScale()
	physW := int32(float64(w.logicalW) * scale)
	physH := int32(float64(w.logicalH) * scale)
	procSetWindowPos.Call(
		uintptr(w.hwnd),
		0,
		0, 0,
		uintptr(physW),
		uintptr(physH),
		uintptr(swpNoMove|swpNoZOrder|swpNoActivate),
	)
}

func (w *AppWindow) positionOnCursorMonitor(forceCenter bool) {
	if w.hwnd == 0 {
		return
	}
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	hMon, _, _ := procMonitorFromPoint.Call(uintptr(*(*uint64)(unsafe.Pointer(&pt))), monitorDefaultToNearest)
	var mi monitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if r == 0 {
		return
	}

	scale := w.dpiScale()
	physW := int32(float64(w.logicalW) * scale)
	physH := int32(float64(w.logicalH) * scale)

	if w.userDragged && !forceCenter {
		var cur rect
		procGetWindowRect.Call(uintptr(w.hwnd), uintptr(unsafe.Pointer(&cur)))
		// Keep within active work area bounds.
		x := cur.Left
		y := cur.Top
		if x < mi.RcWork.Left {
			x = mi.RcWork.Left + 16
		}
		if y < mi.RcWork.Top {
			y = mi.RcWork.Top + 16
		}
		if x+physW > mi.RcWork.Right {
			x = mi.RcWork.Right - physW - 16
		}
		if y+physH > mi.RcWork.Bottom {
			y = mi.RcWork.Bottom - physH - 16
		}
		w.baseX = x
		w.baseY = y
		procSetWindowPos.Call(uintptr(w.hwnd), hwndTopmost, uintptr(x), uintptr(y), uintptr(physW), uintptr(physH), uintptr(swpNoActivate))
		return
	}

	workW := mi.RcWork.Right - mi.RcWork.Left
	workH := mi.RcWork.Bottom - mi.RcWork.Top
	x := mi.RcWork.Left + (workW-physW)/2
	y := mi.RcWork.Top + int32(float64(workH)*0.17)
	if y+physH > mi.RcWork.Bottom-24 {
		y = mi.RcWork.Top + 40
	}
	w.baseX = x
	w.baseY = y
	procSetWindowPos.Call(uintptr(w.hwnd), hwndTopmost, uintptr(x), uintptr(y), uintptr(physW), uintptr(physH), uintptr(swpNoActivate))
}

func (w *AppWindow) setLayered(enable bool) {
	if w.hwnd == 0 || w.layeredActive == enable {
		return
	}
	exStyle, _, _ := procGetWindowLongPtrW.Call(uintptr(w.hwnd), gwlExStyle)
	if enable {
		exStyle |= wsExLayered
	} else {
		exStyle &^= wsExLayered
	}
	procSetWindowLongPtrW.Call(uintptr(w.hwnd), gwlExStyle, exStyle)
	w.layeredActive = enable
}

func (w *AppWindow) setAlpha(alpha uint8) {
	if w.hwnd == 0 {
		return
	}
	procSetLayeredWindowAttributes.Call(uintptr(w.hwnd), 0, uintptr(alpha), lwaAlpha)
}

func (w *AppWindow) stopAnimTimer() {
	if w.hwnd != 0 {
		procKillTimer.Call(uintptr(w.hwnd), timerIDAnim)
	}
}

func (w *AppWindow) finishShowImmediate() {
	w.stopAnimTimer()
	w.animState = animIdle
	w.animCurAlpha = 255
	w.animCurY = w.baseY
	procSetWindowPos.Call(uintptr(w.hwnd), 0, uintptr(w.baseX), uintptr(w.baseY), 0, 0, uintptr(swpNoSize|swpNoZOrder|swpNoActivate))
	w.setLayered(false)
	w.applyDWMStyle()
}

func (w *AppWindow) finishHideImmediate() {
	w.stopAnimTimer()
	w.visible = false
	w.animCurAlpha = 0
	if w.webview != nil {
		w.webview.Hide()
	}
	procShowWindow.Call(uintptr(w.hwnd), swHide)
	w.animState = animIdle
	w.setLayered(false)
	procSetWindowPos.Call(uintptr(w.hwnd), 0, uintptr(w.baseX), uintptr(w.baseY), 0, 0, uintptr(swpNoSize|swpNoZOrder|swpNoActivate))
	if w.webview != nil {
		w.webview.Eval("window.__koifindResetShell && window.__koifindResetShell();")
	}
}

func (w *AppWindow) stepAnimation() {
	switch w.animState {
	case animShowing:
		t := float64(time.Since(w.animStartAt)) / float64(animShowDuration)
		if t >= 1.0 {
			w.finishShowImmediate()
			return
		}
		inv := 1.0 - t
		ease := 1.0 - inv*inv*inv
		alpha := w.animStartAlpha + (255.0-w.animStartAlpha)*ease
		y := w.animStartY + int32(math.Round(float64(w.animTargetY-w.animStartY)*ease))
		w.animCurAlpha = alpha
		w.animCurY = y
		w.setAlpha(uint8(math.Round(alpha)))
		procSetWindowPos.Call(uintptr(w.hwnd), 0, uintptr(w.baseX), uintptr(y), 0, 0, uintptr(swpNoSize|swpNoZOrder|swpNoActivate))

	case animHiding:
		t := float64(time.Since(w.animStartAt)) / float64(animHideDuration)
		if t >= 1.0 {
			w.finishHideImmediate()
			return
		}
		inv := 1.0 - t
		ease := 1.0 - inv*inv
		alpha := w.animStartAlpha * (1.0 - ease)
		y := w.animStartY + int32(math.Round(float64(w.animTargetY-w.animStartY)*ease))
		w.animCurAlpha = alpha
		w.animCurY = y
		w.setAlpha(uint8(math.Round(alpha)))
		procSetWindowPos.Call(uintptr(w.hwnd), 0, uintptr(w.baseX), uintptr(y), 0, 0, uintptr(swpNoSize|swpNoZOrder|swpNoActivate))
	}
}

// ShowAndFocus shows the window on the active monitor and reliably focuses the WebView input.
func (w *AppWindow) ShowAndFocus() {
	w.showAndFocus("show")
}

func (w *AppWindow) showAndFocus(source string) {
	if w.hwnd == 0 {
		return
	}
	reversing := w.animState == animHiding
	w.stopAnimTimer()
	w.shownAt = time.Now()
	if !reversing {
		w.positionOnCursorMonitor(false)
	}

	slideInPx := int32(math.Round(22.0 * w.dpiScale()))
	if reversing {
		w.animStartAlpha = w.animCurAlpha
		w.animStartY = w.animCurY
	} else {
		w.animStartAlpha = 0
		w.animStartY = w.baseY - slideInPx
		w.animCurAlpha = 0
		w.animCurY = w.animStartY
	}
	w.animTargetY = w.baseY

	w.setLayered(true)
	w.setAlpha(uint8(math.Round(w.animStartAlpha)))
	procSetWindowPos.Call(uintptr(w.hwnd), hwndTopmost, uintptr(w.baseX), uintptr(w.animStartY), 0, 0, uintptr(swpNoSize|swpNoActivate))

	fg, _, _ := procGetForegroundWindow.Call()
	if fg != 0 && windows.Handle(fg) != w.hwnd && !shouldKeepOpenForWindow(w.hwnd, windows.Handle(fg), w.ownPID) {
		w.prevFgHwnd = windows.Handle(fg)
	}
	curTID, _, _ := procGetCurrentThreadId.Call()
	var fgTID uintptr
	if fg != 0 {
		fgTID, _, _ = procGetWindowThreadProcessId.Call(fg, 0)
	}
	attached := false
	if fgTID != 0 && fgTID != curTID {
		r, _, _ := procAttachThreadInput.Call(fgTID, curTID, 1)
		attached = r != 0
	}

	procShowWindow.Call(uintptr(w.hwnd), swShow)
	procSetWindowPos.Call(uintptr(w.hwnd), hwndTopmost, 0, 0, 0, 0, uintptr(swpNoMove|swpNoSize))
	procBringWindowToTop.Call(uintptr(w.hwnd))
	procSetForegroundWindow.Call(uintptr(w.hwnd))

	if attached {
		procAttachThreadInput.Call(fgTID, curTID, 0)
	}

	w.visible = true
	w.animState = animShowing
	w.animStartAt = time.Now()
	procSetTimer.Call(uintptr(w.hwnd), timerIDAnim, animTickMs, 0)

	if w.webview != nil {
		w.webview.Show()
		w.webview.Resize()
		w.webview.Focus()
		w.webview.Eval(fmt.Sprintf("window.__koifindOnShow && window.__koifindOnShow(%q);", source))
	}
	logging.Info("ShowAndFocus complete (size=%dx%d)", w.logicalW, w.logicalH)
}

// Hide fades and glides out the floating launcher window cleanly.
func (w *AppWindow) Hide() {
	if w.hwnd == 0 || w.animState == animHiding {
		return
	}
	vis, _, _ := procIsWindowVisible.Call(uintptr(w.hwnd))
	if vis == 0 {
		w.visible = false
		return
	}

	if w.animState == animIdle {
		var cur rect
		procGetWindowRect.Call(uintptr(w.hwnd), uintptr(unsafe.Pointer(&cur)))
		w.baseX = cur.Left
		w.baseY = cur.Top
		w.animStartAlpha = 255
		w.animStartY = w.baseY
	} else {
		// Reversing mid-show.
		w.animStartAlpha = w.animCurAlpha
		w.animStartY = w.animCurY
	}
	w.stopAnimTimer()

	slideOutPx := int32(math.Round(16.0 * w.dpiScale()))
	w.animTargetY = w.baseY - slideOutPx
	w.animCurAlpha = w.animStartAlpha
	w.animCurY = w.animStartY

	w.setLayered(true)
	w.setAlpha(uint8(math.Round(w.animStartAlpha)))
	if w.webview != nil {
		w.webview.Eval("window.__koifindOnHide && window.__koifindOnHide();")
	}

	w.animState = animHiding
	w.animStartAt = time.Now()
	procSetTimer.Call(uintptr(w.hwnd), timerIDAnim, animTickMs, 0)
}

func windowClassName(h windows.Handle) string {
	if h == 0 {
		return ""
	}
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func (w *AppWindow) handleGlobalMouseDown(x, y int32) {
	if w.hwnd == 0 || !w.visible || w.animState == animHiding || w.opts.Pinned {
		return
	}
	if w.tray != nil && w.tray.menuOpen {
		return
	}
	if !w.shownAt.IsZero() && time.Since(w.shownAt) < 120*time.Millisecond {
		return
	}
	var r rect
	procGetWindowRect.Call(uintptr(w.hwnd), uintptr(unsafe.Pointer(&r)))
	if x >= r.Left && x <= r.Right && y >= r.Top && y <= r.Bottom {
		return
	}
	pt := point{X: x, Y: y}
	clickedRaw, _, _ := procWindowFromPoint.Call(uintptr(*(*uint64)(unsafe.Pointer(&pt))))
	clicked := windows.Handle(clickedRaw)
	if clicked != 0 && shouldKeepOpenForWindow(w.hwnd, clicked, w.ownPID) {
		return
	}
	logging.Info("Hiding window on outside click (x=%d y=%d class=%q)", x, y, windowClassName(clicked))
	w.Hide()
}

func isWebView2PopupWindow(h windows.Handle) bool {
	if h == 0 {
		return false
	}
	style, _, _ := procGetWindowLongPtrW.Call(uintptr(h), gwlStyle)
	if style&wsPopup == 0 {
		return false
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(uintptr(h), uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return false
	}
	hProc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(hProc)

	var buf [windows.MAX_PATH]uint16
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(hProc, 0, &buf[0], &size); err != nil {
		return false
	}
	base := strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:size])))
	return base == "msedgewebview2.exe"
}

func shouldKeepOpenForWindow(mainHwnd, nextHwnd windows.Handle, ownPID uint32) bool {
	if nextHwnd == 0 {
		return false
	}
	if nextHwnd == mainHwnd {
		return true
	}
	if isChild, _, _ := procIsChild.Call(uintptr(mainHwnd), uintptr(nextHwnd)); isChild != 0 {
		return true
	}
	if rootOwner, _, _ := procGetAncestor.Call(uintptr(nextHwnd), gaRootOwner); windows.Handle(rootOwner) == mainHwnd {
		return true
	}
	if ownPID != 0 {
		var nextPID uint32
		procGetWindowThreadProcessId.Call(uintptr(nextHwnd), uintptr(unsafe.Pointer(&nextPID)))
		if nextPID == ownPID {
			return true
		}
	}
	cls := windowClassName(nextHwnd)
	for _, prefix := range []string{"SoPY_", "Sogou_", "MSCTFIME", "IME", "CicMarshalWndClass"} {
		if strings.HasPrefix(cls, prefix) {
			return true
		}
	}
	if strings.HasPrefix(cls, "Chrome_WidgetWin") && isWebView2PopupWindow(nextHwnd) {
		return true
	}
	return false
}

// HideAndRestoreFocus hides the launcher and returns keyboard focus to the previous window.
func (w *AppWindow) HideAndRestoreFocus() {
	if w.hwnd == 0 {
		return
	}
	prev := w.prevFgHwnd
	w.prevFgHwnd = 0
	w.Hide()
	if prev != 0 && prev != w.hwnd {
		isWin, _, _ := procIsWindow.Call(uintptr(prev))
		isVis, _, _ := procIsWindowVisible.Call(uintptr(prev))
		if isWin != 0 && isVis != 0 {
			procSetForegroundWindow.Call(uintptr(prev))
		}
	}
}

// Toggle shows or hides the launcher window.
func (w *AppWindow) Toggle() {
	if w.hwnd == 0 {
		return
	}
	vis, _, _ := procIsWindowVisible.Call(uintptr(w.hwnd))
	if (vis != 0 || w.visible) && w.animState != animHiding {
		logging.Info("Toggle hiding window")
		w.HideAndRestoreFocus()
	} else {
		logging.Info("Toggle showing window")
		w.showAndFocus("hotkey")
	}
}

// StartDrag begins a native Win32 caption drag from the web UI header.
func (w *AppWindow) StartDrag() {
	if w.hwnd == 0 {
		return
	}
	if w.animState == animShowing {
		w.finishShowImmediate()
	}
	w.userDragged = true
	procReleaseCapture.Call()
	procSendMessageW.Call(uintptr(w.hwnd), wmNCLButtonDn, htCaption, 0)
}

// EvalJS runs JavaScript inside WebView2.
func (w *AppWindow) EvalJS(script string) {
	if w.webview != nil {
		w.webview.Eval(script)
	}
}

// Quit destroys the Win32 window and exits the message loop cleanly.
func (w *AppWindow) Quit() {
	w.stopAnimTimer()
	if w.webview != nil {
		w.webview.Shutdown()
	}
	if w.hwnd != 0 {
		procDestroyWindow.Call(uintptr(w.hwnd))
	}
}

func (w *AppWindow) cleanup() {
	if w.tray != nil {
		w.tray.Destroy()
		w.tray = nil
	}
	if w.hIcon != 0 {
		procDestroyIcon.Call(uintptr(w.hIcon))
		w.hIcon = 0
	}
	logging.Info("Win32 window cleaned up")
}
