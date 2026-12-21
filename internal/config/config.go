package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// Config holds persistent user settings for KoiFind.
type Config struct {
	TriggerKey       string   `json:"triggerKey"`
	DoubleTapMs      int      `json:"doubleTapMs"`
	MaxHoldMs        int      `json:"maxHoldMs"`
	FallbackHotkey   string   `json:"fallbackHotkey"`
	Drives           []string `json:"drives"`
	ExcludeDirs      []string `json:"excludeDirs"`
	IncludeHidden    bool     `json:"includeHidden"`
	IncludeSystem    bool     `json:"includeSystem"`
	Theme            string   `json:"theme"`
	Backdrop         string   `json:"backdrop"`
	SakuraPetals     bool     `json:"sakuraPetals"`
	EnterAction      string   `json:"enterAction"`
	Pinned             bool     `json:"pinned"`
	StartWithWindows   bool     `json:"startWithWindows"`
	AutoPasteClipboard bool     `json:"autoPasteClipboard"`
	AutoCheckUpdates   bool     `json:"autoCheckUpdates"`
	AutoInstallUpdates bool     `json:"autoInstallUpdates"`
	MaxResults         int      `json:"maxResults"`
}

// DefaultConfig returns sensible defaults tailored to Windows 11 and KoiMoe styling.
func DefaultConfig() Config {
	return Config{
		TriggerKey:     "ctrl",
		DoubleTapMs:    380,
		MaxHoldMs:      280,
		FallbackHotkey: "Alt+Space",
		Drives:         DetectFixedDrives(),
		ExcludeDirs: []string{
			"$Recycle.Bin",
			"System Volume Information",
			`Windows\WinSxS`,
			`Windows\Servicing`,
			`Windows\Installer`,
			`Windows\SoftwareDistribution`,
			"$WINDOWS.~BT",
			`.git\objects`,
			`node_modules\.cache`,
			`AppData\Local\Temp`,
			`Library\Artifacts`,
			`Library\Bee`,
			`Library\PackageCache`,
			`Library\ShaderCache`,
			`Library\Il2cppBuildCache`,
			`Library\StateCache`,
			"VRChatCache",
			".pnpm-store",
		},
		IncludeHidden:    false,
		IncludeSystem:    false,
		Theme:            "sakura-light",
		Backdrop:         "acrylic",
		SakuraPetals:     false,
		EnterAction:      "open",
		Pinned:             false,
		StartWithWindows:   false,
		AutoPasteClipboard: true,
		AutoCheckUpdates:   true,
		AutoInstallUpdates: true,
		MaxResults:         80,
	}
}

// DetectFixedDrives enumerates fixed local drive roots (e.g. ["C:", "D:"]).
func DetectFixedDrives() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil || mask == 0 {
		return []string{"C:"}
	}
	var drives []string
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		letter := string(rune('A' + i))
		root := letter + `:\`
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		dt := windows.GetDriveType(rootPtr)
		if dt == windows.DRIVE_FIXED {
			drives = append(drives, letter+":")
		}
	}
	if len(drives) == 0 {
		return []string{"C:"}
	}
	return drives
}

// Normalize clamps and sanitizes config values to valid ranges.
func (c *Config) Normalize() {
	switch strings.ToLower(strings.TrimSpace(c.TriggerKey)) {
	case "ctrl", "lctrl", "rctrl", "alt", "shift", "off":
		c.TriggerKey = strings.ToLower(strings.TrimSpace(c.TriggerKey))
	default:
		c.TriggerKey = "ctrl"
	}

	if c.DoubleTapMs < 180 {
		if c.DoubleTapMs == 0 {
			c.DoubleTapMs = 380
		} else {
			c.DoubleTapMs = 180
		}
	} else if c.DoubleTapMs > 700 {
		c.DoubleTapMs = 700
	}

	if c.MaxHoldMs < 100 {
		if c.MaxHoldMs == 0 {
			c.MaxHoldMs = 280
		} else {
			c.MaxHoldMs = 100
		}
	} else if c.MaxHoldMs > 500 {
		c.MaxHoldMs = 500
	}

	switch strings.TrimSpace(c.FallbackHotkey) {
	case "Alt+Space", "Ctrl+Space", "Win+Shift+F", "off", "":
		if c.FallbackHotkey == "" {
			c.FallbackHotkey = "Alt+Space"
		}
	default:
		c.FallbackHotkey = "Alt+Space"
	}

	if len(c.Drives) == 0 {
		c.Drives = DetectFixedDrives()
	} else {
		seen := make(map[string]bool, len(c.Drives))
		cleaned := make([]string, 0, len(c.Drives))
		for _, d := range c.Drives {
			d = strings.ToUpper(strings.TrimSpace(d))
			d = strings.TrimRight(d, `\/`)
			if len(d) == 1 && d[0] >= 'A' && d[0] <= 'Z' {
				d += ":"
			}
			if len(d) == 2 && d[1] == ':' && !seen[d] {
				seen[d] = true
				cleaned = append(cleaned, d)
			}
		}
		if len(cleaned) == 0 {
			cleaned = DetectFixedDrives()
		}
		c.Drives = cleaned
	}

	if c.ExcludeDirs == nil {
		c.ExcludeDirs = DefaultConfig().ExcludeDirs
	} else {
		cleanedEx := make([]string, 0, len(c.ExcludeDirs))
		for _, ex := range c.ExcludeDirs {
			ex = strings.TrimSpace(strings.ReplaceAll(ex, "/", `\`))
			ex = strings.Trim(ex, `\`)
			if ex != "" {
				cleanedEx = append(cleanedEx, ex)
			}
		}
		c.ExcludeDirs = cleanedEx
	}

	switch c.Theme {
	case "sakura-light", "sakura-night", "soft-blue", "soft-yellow", "soft-mint", "soft-lavender", "ocean-night", "system":
	default:
		c.Theme = "sakura-light"
	}

	switch c.Backdrop {
	case "acrylic", "glass":
	default:
		c.Backdrop = "acrylic"
	}

	switch c.EnterAction {
	case "open", "copy-path", "reveal":
	default:
		c.EnterAction = "open"
	}

	if c.MaxResults < 20 {
		if c.MaxResults == 0 {
			c.MaxResults = 80
		} else {
			c.MaxResults = 20
		}
	} else if c.MaxResults > 200 {
		c.MaxResults = 200
	}
}

// Store provides thread-safe atomic load/save access to Config.
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// DefaultConfigPath returns %LOCALAPPDATA%\KoiFind\config.json.
func DefaultConfigPath() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		var err error
		base, err = os.UserConfigDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(base, "KoiFind", "config.json"), nil
}

// LoadStore loads config from path (or defaults if missing).
func LoadStore(path string) (*Store, error) {
	cfg := DefaultConfig()
	data, err := os.ReadFile(path)
	if err == nil && len(data) > 0 {
		if uErr := json.Unmarshal(data, &cfg); uErr != nil {
			// Fall back to defaults on corrupt config rather than failing startup.
			cfg = DefaultConfig()
		}
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	cfg.Normalize()

	s := &Store{path: path, cfg: cfg}
	if os.IsNotExist(err) {
		_ = s.Save(cfg)
	}
	return s, nil
}

// Get returns a copy of the current configuration.
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.cfg
	out.Drives = append([]string(nil), s.cfg.Drives...)
	out.ExcludeDirs = append([]string(nil), s.cfg.ExcludeDirs...)
	return out
}

// Save normalizes and atomically persists cfg to disk.
func (s *Store) Save(cfg Config) error {
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	tmpPath := s.path + ".tmp"
	if err := os.WriteFile(tmpPath, payload, 0o644); err != nil {
		return err
	}

	fromPtr, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(s.path)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return err
	}

	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	return nil
}
