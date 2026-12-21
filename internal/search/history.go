package search

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"koifind/internal/index"
)

type HistoryEntry struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	ParentDir string `json:"parentDir"`
	Ext       string `json:"ext"`
	IsDir     bool   `json:"isDir"`
	Count     int    `json:"count"`
	LastUsed  int64  `json:"lastUsed"` // Unix seconds
}

// History tracks frequently and recently opened/copied paths.
type History struct {
	mu      sync.RWMutex
	path    string
	entries map[string]*HistoryEntry // lowercase path -> entry
}

// DefaultHistoryPath returns %LOCALAPPDATA%\KoiFind\history.json.
func DefaultHistoryPath() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		var err error
		base, err = os.UserConfigDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(base, "KoiFind", "history.json"), nil
}

// LoadHistory reads history from path or returns an empty tracker.
func LoadHistory(path string) *History {
	h := &History{
		path:    path,
		entries: make(map[string]*HistoryEntry),
	}
	if path == "" {
		return h
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return h
	}
	var list []*HistoryEntry
	if err := json.Unmarshal(data, &list); err == nil {
		for _, e := range list {
			if e != nil && e.Path != "" {
				h.entries[strings.ToLower(e.Path)] = e
			}
		}
	}
	return h
}

// Record logs an open/copy/reveal interaction for frecency ranking.
func (h *History) Record(item index.ItemMeta) {
	if h == nil || item.Path == "" {
		return
	}
	key := strings.ToLower(filepath.Clean(item.Path))
	now := time.Now().Unix()

	h.mu.Lock()
	if existing, ok := h.entries[key]; ok {
		existing.Count++
		existing.LastUsed = now
		existing.Path = item.Path
		existing.Name = item.Name
		existing.ParentDir = item.ParentDir
		existing.Ext = item.Ext
		existing.IsDir = item.IsDir
	} else {
		h.entries[key] = &HistoryEntry{
			Path:      item.Path,
			Name:      item.Name,
			ParentDir: item.ParentDir,
			Ext:       item.Ext,
			IsDir:     item.IsDir,
			Count:     1,
			LastUsed:  now,
		}
	}
	// Cap total stored history entries to 400.
	if len(h.entries) > 400 {
		h.pruneLocked(300)
	}
	h.mu.Unlock()

	_ = h.Save()
}

func (h *History) pruneLocked(keep int) {
	list := make([]*HistoryEntry, 0, len(h.entries))
	for _, e := range h.entries {
		list = append(list, e)
	}
	now := time.Now().Unix()
	sort.Slice(list, func(i, j int) bool {
		return frecencyScore(list[i], now) > frecencyScore(list[j], now)
	})
	next := make(map[string]*HistoryEntry, keep)
	for i := 0; i < len(list) && i < keep; i++ {
		next[strings.ToLower(list[i].Path)] = list[i]
	}
	h.entries = next
}

// Bonus returns a ranking boost (0..260) for a given full path.
func (h *History) Bonus(fullPath string, nowUnix int64) float64 {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	e, ok := h.entries[strings.ToLower(fullPath)]
	h.mu.RUnlock()
	if !ok {
		return 0
	}
	return frecencyScore(e, nowUnix)
}

func frecencyScore(e *HistoryEntry, nowUnix int64) float64 {
	ageHours := float64(nowUnix-e.LastUsed) / 3600.0
	if ageHours < 0 {
		ageHours = 0
	}
	decay := math.Exp(-ageHours / (24.0 * 14.0))
	freq := math.Min(float64(e.Count), 30.0) * 6.0
	recency := 80.0 * decay
	return math.Min(260.0, freq+recency)
}

// Recent returns top recent/frequent items ordered by frecency.
func (h *History) Recent(limit int) []HistoryEntry {
	if h == nil || limit <= 0 {
		return nil
	}
	h.mu.RLock()
	list := make([]*HistoryEntry, 0, len(h.entries))
	for _, e := range h.entries {
		list = append(list, e)
	}
	h.mu.RUnlock()

	now := time.Now().Unix()
	sort.Slice(list, func(i, j int) bool {
		if list[i].LastUsed != list[j].LastUsed {
			return list[i].LastUsed > list[j].LastUsed
		}
		return frecencyScore(list[i], now) > frecencyScore(list[j], now)
	})
	if len(list) > limit {
		list = list[:limit]
	}
	out := make([]HistoryEntry, len(list))
	for i, e := range list {
		out[i] = *e
	}
	return out
}

// Save atomically persists history to disk.
func (h *History) Save() error {
	if h == nil || h.path == "" {
		return nil
	}
	h.mu.RLock()
	list := make([]*HistoryEntry, 0, len(h.entries))
	for _, e := range h.entries {
		list = append(list, e)
	}
	h.mu.RUnlock()

	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := h.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	fromPtr, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(h.path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING)
}
