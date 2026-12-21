package win32

import (
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"koifind/internal/logging"
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14

	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmSysKeyDown = 0x0104
	wmSysKeyUp   = 0x0105

	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmRButtonDown = 0x0204
	wmMButtonDown = 0x0207
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B

	vkShift    = 0x10
	vkControl  = 0x11
	vkMenu     = 0x12
	vkLShift   = 0xA0
	vkRShift   = 0xA1
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
	vkSpace    = 0x20
	vkF        = 0x46
	vkLWin     = 0x5B
	vkRWin     = 0x5C
)

type kbdLLHookStruct struct {
	VKCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type msLLHookStruct struct {
	Pt          point
	MouseData   uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

var (
	procSetWindowsHookExW   = modUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = modUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = modUser32.NewProc("CallNextHookEx")
	procGetAsyncKeyState    = modUser32.NewProc("GetAsyncKeyState")
	procPostThreadMessageW  = modUser32.NewProc("PostThreadMessageW")
	procGetCurrentThreadId  = modKernel.NewProc("GetCurrentThreadId")
)

// DoubleTapDetector is a deterministic state machine for double-tap modifier detection.
type DoubleTapDetector struct {
	mu                sync.Mutex
	triggerKey        string // "ctrl", "lctrl", "rctrl", "alt", "shift", "off"
	doubleTapInterval time.Duration
	maxHoldDuration   time.Duration

	down             bool
	dirty            bool
	downAt           time.Time
	lastCleanRelease time.Time
}

// NewDoubleTapDetector creates a detector configured with triggerKey and timing thresholds.
func NewDoubleTapDetector(triggerKey string, doubleTapMs, maxHoldMs int) *DoubleTapDetector {
	d := &DoubleTapDetector{}
	d.Configure(triggerKey, doubleTapMs, maxHoldMs)
	return d
}

// Configure updates trigger key and timing thresholds cleanly.
func (d *DoubleTapDetector) Configure(triggerKey string, doubleTapMs, maxHoldMs int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.triggerKey = strings.ToLower(strings.TrimSpace(triggerKey))
	if d.triggerKey == "" {
		d.triggerKey = "ctrl"
	}
	if doubleTapMs <= 0 {
		doubleTapMs = 380
	}
	if maxHoldMs <= 0 {
		maxHoldMs = 280
	}
	d.doubleTapInterval = time.Duration(doubleTapMs) * time.Millisecond
	d.maxHoldDuration = time.Duration(maxHoldMs) * time.Millisecond
	d.down = false
	d.dirty = false
	d.lastCleanRelease = time.Time{}
}

func (d *DoubleTapDetector) matchesVK(vk uint32) bool {
	switch d.triggerKey {
	case "ctrl":
		return vk == vkLControl || vk == vkRControl || vk == vkControl
	case "lctrl":
		return vk == vkLControl
	case "rctrl":
		return vk == vkRControl
	case "alt":
		return vk == vkLMenu || vk == vkRMenu || vk == vkMenu
	case "shift":
		return vk == vkLShift || vk == vkRShift || vk == vkShift
	case "off":
		return false
	default:
		return vk == vkLControl || vk == vkRControl || vk == vkControl
	}
}

// OnKey processes a key event and returns true when a clean double-tap completes.
func (d *DoubleTapDetector) OnKey(vk uint32, isDown bool, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.triggerKey == "off" {
		return false
	}

	if !d.matchesVK(vk) {
		// Any other key pressed/released invalidates current or pending tap.
		d.dirty = true
		d.lastCleanRelease = time.Time{}
		return false
	}

	if isDown {
		// Ignore key auto-repeat while already down.
		if d.down {
			return false
		}
		d.down = true
		d.dirty = false
		d.downAt = now
		return false
	}

	// Key release:
	if !d.down {
		return false
	}
	d.down = false

	held := now.Sub(d.downAt)
	if d.dirty || held > d.maxHoldDuration {
		d.dirty = false
		d.lastCleanRelease = time.Time{}
		return false
	}

	if !d.lastCleanRelease.IsZero() && d.downAt.Sub(d.lastCleanRelease) <= d.doubleTapInterval {
		// Double-tap triggered! Reset so triple-tap doesn't double-fire.
		d.lastCleanRelease = time.Time{}
		return true
	}

	d.lastCleanRelease = now
	return false
}

// OnMouseActivity cancels any in-progress or pending tap (e.g. Ctrl+Click, Ctrl+Wheel).
func (d *DoubleTapDetector) OnMouseActivity() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		d.dirty = true
	}
	d.lastCleanRelease = time.Time{}
}

// GlobalHotkey installs WH_KEYBOARD_LL and WH_MOUSE_LL hooks on a dedicated OS thread.
type GlobalHotkey struct {
	detector       *DoubleTapDetector
	fallbackMu     sync.RWMutex
	fallbackHotkey string
	onToggle       func()
	onMouseDown    atomic.Pointer[func(x, y int32)]

	threadID uint32
	stopOnce sync.Once
}

// SetMouseDownHandler registers a non-blocking callback invoked on global mouse button down events.
func (gh *GlobalHotkey) SetMouseDownHandler(fn func(x, y int32)) {
	if gh == nil {
		return
	}
	if fn == nil {
		gh.onMouseDown.Store(nil)
		return
	}
	gh.onMouseDown.Store(&fn)
}

var activeHotkey atomic.Pointer[GlobalHotkey]

// StartGlobalHotkey installs low-level hooks and invokes onToggle when triggered.
func StartGlobalHotkey(triggerKey string, doubleTapMs, maxHoldMs int, fallbackHotkey string, onToggle func()) *GlobalHotkey {
	gh := &GlobalHotkey{
		detector:       NewDoubleTapDetector(triggerKey, doubleTapMs, maxHoldMs),
		fallbackHotkey: fallbackHotkey,
		onToggle:       onToggle,
	}
	activeHotkey.Store(gh)

	ready := make(chan struct{})
	logging.SafeGo("global-hotkey-hook", func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		tid, _, _ := procGetCurrentThreadId.Call()
		gh.threadID = uint32(tid)

		kbdProc := syscall.NewCallback(lowLevelKeyboardProc)
		msProc := syscall.NewCallback(lowLevelMouseProc)

		hKbd, _, errK := procSetWindowsHookExW.Call(whKeyboardLL, kbdProc, 0, 0)
		if hKbd == 0 {
			logging.Error("SetWindowsHookExW WH_KEYBOARD_LL failed: %v", errK)
		} else {
			logging.Info("Global WH_KEYBOARD_LL hook installed")
		}
		hMs, _, errM := procSetWindowsHookExW.Call(whMouseLL, msProc, 0, 0)
		if hMs == 0 {
			logging.Warn("SetWindowsHookExW WH_MOUSE_LL failed: %v", errM)
		}
		close(ready)

		var msg winMsg
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
		}

		if hKbd != 0 {
			procUnhookWindowsHookEx.Call(hKbd)
		}
		if hMs != 0 {
			procUnhookWindowsHookEx.Call(hMs)
		}
	})
	<-ready
	return gh
}

// UpdateConfig updates the hotkey configuration live without reinstalling hooks.
func (gh *GlobalHotkey) UpdateConfig(triggerKey string, doubleTapMs, maxHoldMs int, fallbackHotkey string) {
	if gh == nil {
		return
	}
	gh.detector.Configure(triggerKey, doubleTapMs, maxHoldMs)
	gh.fallbackMu.Lock()
	gh.fallbackHotkey = fallbackHotkey
	gh.fallbackMu.Unlock()
}

// Stop posts WM_QUIT to the hook thread and cleans up hooks.
func (gh *GlobalHotkey) Stop() {
	if gh == nil {
		return
	}
	gh.stopOnce.Do(func() {
		activeHotkey.CompareAndSwap(gh, nil)
		if gh.threadID != 0 {
			procPostThreadMessageW.Call(uintptr(gh.threadID), wmQuit, 0, 0)
		}
	})
}

func isKeyDownAsync(vk uint32) bool {
	r, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return (uint16(r) & 0x8000) != 0
}

func lowLevelKeyboardProc(nCode int32, wParam uintptr, lParam uintptr) uintptr {
	if nCode >= 0 && lParam != 0 {
		gh := activeHotkey.Load()
		if gh != nil {
			kb := (*kbdLLHookStruct)(unsafe.Pointer(lParam))
			isDown := wParam == wmKeyDown || wParam == wmSysKeyDown
			isUp := wParam == wmKeyUp || wParam == wmSysKeyUp

			if isDown || isUp {
				if gh.detector.OnKey(kb.VKCode, isDown, time.Now()) {
					logging.Info("Double-tap hotkey triggered")
					if gh.onToggle != nil {
						gh.onToggle()
					}
				}
			}

			// Optional fallback shortcut (Alt+Space / Ctrl+Space / Win+Shift+F)
			if isDown {
				gh.fallbackMu.RLock()
				fb := gh.fallbackHotkey
				gh.fallbackMu.RUnlock()
				if fb != "" && fb != "off" && matchesFallback(fb, kb.VKCode) {
					if gh.onToggle != nil {
						gh.onToggle()
					}
					return 1 // swallow fallback chord cleanly
				}
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return r
}

func matchesFallback(fb string, vk uint32) bool {
	switch fb {
	case "Alt+Space":
		return vk == vkSpace && (isKeyDownAsync(vkLMenu) || isKeyDownAsync(vkRMenu)) && !isKeyDownAsync(vkLControl) && !isKeyDownAsync(vkRControl)
	case "Ctrl+Space":
		return vk == vkSpace && (isKeyDownAsync(vkLControl) || isKeyDownAsync(vkRControl)) && !isKeyDownAsync(vkLMenu) && !isKeyDownAsync(vkRMenu)
	case "Win+Shift+F":
		return vk == vkF && (isKeyDownAsync(vkLWin) || isKeyDownAsync(vkRWin)) && (isKeyDownAsync(vkLShift) || isKeyDownAsync(vkRShift))
	}
	return false
}

func lowLevelMouseProc(nCode int32, wParam uintptr, lParam uintptr) uintptr {
	if nCode >= 0 && wParam != wmMouseMove {
		switch wParam {
		case wmLButtonDown, wmRButtonDown, wmMButtonDown, wmXButtonDown:
			if gh := activeHotkey.Load(); gh != nil {
				gh.detector.OnMouseActivity()
				if lParam != 0 {
					if cb := gh.onMouseDown.Load(); cb != nil && *cb != nil {
						ms := (*msLLHookStruct)(unsafe.Pointer(lParam))
						(*cb)(ms.Pt.X, ms.Pt.Y)
					}
				}
			}
		case wmMouseWheel:
			if gh := activeHotkey.Load(); gh != nil {
				gh.detector.OnMouseActivity()
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return r
}
