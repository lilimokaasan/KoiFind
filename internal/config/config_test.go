package config

import (
	"path/filepath"
	"testing"
)

func TestConfigNormalizeClampsAndSanitizes(t *testing.T) {
	c := Config{
		TriggerKey:     "LCTRL",
		DoubleTapMs:    50,
		MaxHoldMs:      999,
		FallbackHotkey: "invalid",
		Drives:         []string{"c\\", "D:", "c:", "bad"},
		ExcludeDirs:    []string{` /Windows/WinSxS/ `, ""},
		Theme:          "unknown",
		Backdrop:       "unknown",
		EnterAction:    "unknown",
		MaxResults:     500,
	}
	c.Normalize()

	if c.TriggerKey != "lctrl" {
		t.Fatalf("TriggerKey = %q, want lctrl", c.TriggerKey)
	}
	if c.DoubleTapMs != 180 {
		t.Fatalf("DoubleTapMs = %d, want 180", c.DoubleTapMs)
	}
	if c.MaxHoldMs != 500 {
		t.Fatalf("MaxHoldMs = %d, want 500", c.MaxHoldMs)
	}
	if c.FallbackHotkey != "Alt+Space" {
		t.Fatalf("FallbackHotkey = %q, want Alt+Space", c.FallbackHotkey)
	}
	if len(c.Drives) != 2 || c.Drives[0] != "C:" || c.Drives[1] != "D:" {
		t.Fatalf("Drives = %v, want [C: D:]", c.Drives)
	}
	if len(c.ExcludeDirs) != 1 || c.ExcludeDirs[0] != `Windows\WinSxS` {
		t.Fatalf("ExcludeDirs = %v", c.ExcludeDirs)
	}
	if c.Theme != "sakura-light" || c.Backdrop != "acrylic" || c.EnterAction != "open" {
		t.Fatalf("unexpected theme/backdrop/enterAction: %+v", c)
	}
	if c.MaxResults != 200 {
		t.Fatalf("MaxResults = %d, want 200", c.MaxResults)
	}
}

func TestConfigStoreAtomicRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	store, err := LoadStore(path)
	if err != nil {
		t.Fatalf("LoadStore failed: %v", err)
	}

	cfg := store.Get()
	if !cfg.AutoPasteClipboard {
		t.Fatalf("expected AutoPasteClipboard default to be true")
	}
	cfg.Theme = "sakura-night"
	cfg.DoubleTapMs = 420
	cfg.Pinned = true
	cfg.AutoPasteClipboard = false
	if err := store.Save(cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	reloaded, err := LoadStore(path)
	if err != nil {
		t.Fatalf("reload LoadStore failed: %v", err)
	}
	got := reloaded.Get()
	if got.Theme != "sakura-night" || got.DoubleTapMs != 420 || !got.Pinned || got.AutoPasteClipboard {
		t.Fatalf("reloaded config mismatch: %+v", got)
	}
}

func TestConfigNormalizeSupportsPastelThemes(t *testing.T) {
	themes := []string{"sakura-light", "sakura-night", "soft-blue", "soft-yellow", "soft-mint", "soft-lavender", "ocean-night", "system"}
	for _, th := range themes {
		c := Config{Theme: th}
		c.Normalize()
		if c.Theme != th {
			t.Fatalf("Normalize() changed valid theme %q to %q", th, c.Theme)
		}
	}
}
