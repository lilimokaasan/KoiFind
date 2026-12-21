package win32

import (
	"testing"
	"time"
)

func TestDoubleTapDetectorCleanDoubleCtrl(t *testing.T) {
	d := NewDoubleTapDetector("ctrl", 380, 280)
	t0 := time.Now()

	if d.OnKey(vkLControl, true, t0) {
		t.Fatal("first down should not trigger")
	}
	// Auto-repeat while held should be ignored.
	if d.OnKey(vkLControl, true, t0.Add(30*time.Millisecond)) {
		t.Fatal("auto-repeat should not trigger")
	}
	if d.OnKey(vkLControl, false, t0.Add(60*time.Millisecond)) {
		t.Fatal("first release should not trigger")
	}
	if d.OnKey(vkLControl, true, t0.Add(140*time.Millisecond)) {
		t.Fatal("second down should not trigger")
	}
	if !d.OnKey(vkLControl, false, t0.Add(190*time.Millisecond)) {
		t.Fatal("second clean release within 380ms should trigger!")
	}
	// A third tap immediately after must NOT double-trigger.
	d.OnKey(vkLControl, true, t0.Add(230*time.Millisecond))
	if d.OnKey(vkLControl, false, t0.Add(260*time.Millisecond)) {
		t.Fatal("third tap should reset and wait for another pair")
	}
}

func TestDoubleTapDetectorIgnoresCtrlCAndCtrlClick(t *testing.T) {
	d := NewDoubleTapDetector("ctrl", 380, 280)
	t0 := time.Now()

	// Ctrl+C then Ctrl+C quickly must NOT trigger!
	d.OnKey(vkLControl, true, t0)
	d.OnKey('C', true, t0.Add(20*time.Millisecond))
	d.OnKey('C', false, t0.Add(40*time.Millisecond))
	if d.OnKey(vkLControl, false, t0.Add(60*time.Millisecond)) {
		t.Fatal("dirty first Ctrl release should not trigger")
	}

	d.OnKey(vkLControl, true, t0.Add(120*time.Millisecond))
	if d.OnKey(vkLControl, false, t0.Add(160*time.Millisecond)) {
		t.Fatal("second Ctrl after Ctrl+C should not trigger")
	}

	// Ctrl+Click must NOT trigger!
	d.OnKey(vkLControl, true, t0.Add(500*time.Millisecond))
	d.OnMouseActivity()
	d.OnKey(vkLControl, false, t0.Add(540*time.Millisecond))
	d.OnKey(vkLControl, true, t0.Add(600*time.Millisecond))
	if d.OnKey(vkLControl, false, t0.Add(640*time.Millisecond)) {
		t.Fatal("Ctrl after Ctrl+Click should not trigger")
	}
}

func TestDoubleTapDetectorIgnoresLongHoldAndSlowInterval(t *testing.T) {
	d := NewDoubleTapDetector("ctrl", 350, 250)
	t0 := time.Now()

	// Long hold (> 250ms) invalidates tap.
	d.OnKey(vkLControl, true, t0)
	d.OnKey(vkLControl, false, t0.Add(300*time.Millisecond))
	d.OnKey(vkLControl, true, t0.Add(360*time.Millisecond))
	if d.OnKey(vkLControl, false, t0.Add(400*time.Millisecond)) {
		t.Fatal("long hold first tap should not trigger")
	}

	// Too slow between taps (> 350ms).
	t1 := t0.Add(2 * time.Second)
	d.OnKey(vkLControl, true, t1)
	d.OnKey(vkLControl, false, t1.Add(40*time.Millisecond))
	d.OnKey(vkLControl, true, t1.Add(450*time.Millisecond))
	if d.OnKey(vkLControl, false, t1.Add(490*time.Millisecond)) {
		t.Fatal("slow second tap should not trigger")
	}
}
