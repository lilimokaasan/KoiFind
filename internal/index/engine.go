package index

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"koifind/internal/config"
	"koifind/internal/logging"
)

// Engine manages per-volume indexes, cache loading, scanning, watching, and status events.
type Engine struct {
	mu             sync.RWMutex
	vols           map[string]*VolumeIndex
	driveOrder     []string
	scanningCounts map[string][2]int
	opts           WalkOptions
	cachePath      string
	state          string // "loading", "indexing", "ready"
	backend        string // "cache", "walker", "ntfs", "ntfs-service"
	activeDrive    string
	lastScanMs     int64
	watching       bool
	lastError      string
	elevated       bool

	svcMu        sync.Mutex
	svcInstalled bool
	svcRunning   bool
	svcCheckedAt time.Time

	scanCancel context.CancelFunc
	listeners  map[chan IndexStats]struct{}
	listMu     sync.Mutex
}

// NewEngine creates an index engine configured from cfg.
func NewEngine(cfg config.Config, cachePath string, elevated bool) *Engine {
	e := &Engine{
		vols:           make(map[string]*VolumeIndex),
		scanningCounts: make(map[string][2]int),
		cachePath:      cachePath,
		state:          "loading",
		backend:        "walker",
		elevated:       elevated,
		listeners:      make(map[chan IndexStats]struct{}),
	}
	e.applyConfigLocked(cfg)
	return e
}

func (e *Engine) applyConfigLocked(cfg config.Config) {
	e.driveOrder = append([]string(nil), cfg.Drives...)
	e.opts = WalkOptions{
		ExcludeDirs:   append([]string(nil), cfg.ExcludeDirs...),
		IncludeHidden: cfg.IncludeHidden,
		IncludeSystem: cfg.IncludeSystem,
	}
	nextVols := make(map[string]*VolumeIndex, len(cfg.Drives))
	for _, d := range cfg.Drives {
		key := strings.ToUpper(strings.TrimRight(d, `\`))
		if existing, ok := e.vols[key]; ok {
			nextVols[key] = existing
		} else {
			nextVols[key] = NewVolumeIndex(key)
		}
	}
	e.vols = nextVols
}

// Start loads cached snapshots if available, then starts live indexing & watchers.
func (e *Engine) Start(ctx context.Context) {
	warmLoaded := false
	cacheAgeSec := int64(0)
	if e.cachePath != "" {
		if cachedVols, savedAt, err := LoadCache(e.cachePath); err == nil && len(cachedVols) > 0 {
			e.mu.Lock()
			matched := 0
			for _, cv := range cachedVols {
				key := strings.ToUpper(strings.TrimRight(cv.Drive, `\`))
				if _, wanted := e.vols[key]; wanted {
					e.vols[key] = cv
					matched++
				}
			}
			allCovered := matched == len(e.driveOrder)
			e.backend = "cache"
			e.state = "ready"
			e.mu.Unlock()
			cacheAgeSec = time.Now().Unix() - savedAt
			warmLoaded = allCovered && cacheAgeSec >= 0 && cacheAgeSec < 6*3600
			logging.Info("loaded cached index (%d volumes, saved %ds ago, warm=%v)", len(cachedVols), cacheAgeSec, warmLoaded)
			e.broadcast()
		}
	}

	if warmLoaded {
		e.startWatchOnly(ctx)
		return
	}
	e.startScan(ctx)
}

func (e *Engine) startWatchOnly(parentCtx context.Context) {
	e.mu.Lock()
	if e.scanCancel != nil {
		e.scanCancel()
	}
	watchCtx, cancel := context.WithCancel(parentCtx)
	e.scanCancel = watchCtxCancel(cancel)
	drives := append([]string(nil), e.driveOrder...)
	opts := e.opts
	vols := make([]*VolumeIndex, 0, len(drives))
	for _, d := range drives {
		if v, ok := e.vols[d]; ok {
			vols = append(vols, v)
		}
	}
	e.mu.Unlock()

	logging.SafeGo("warm-watch-start", func() {
		// If KoiFindService is running, switch to NTFS service pipe automatically.
		if pipeFile, err := connectServicePipe(); err == nil {
			logging.Info("connected to KoiFindService pipe for NTFS MFT+USN streaming")
			e.runServiceClientLoop(watchCtx, pipeFile, drives)
			return
		}

		watchingAny := false
		var hotReconcileVols []*VolumeIndex
		for _, v := range vols {
			if e.elevated && CanAccessNTFS(v.Drive) && v.USNJournalID != 0 {
				if err := StartUSNTailer(watchCtx, v, opts, e.broadcast); err == nil {
					watchingAny = true
					continue
				}
			}
			if err := WatchVolume(watchCtx, v, opts, e.broadcast); err == nil {
				watchingAny = true
				WatchHotDirs(watchCtx, v, opts, e.broadcast)
				hotReconcileVols = append(hotReconcileVols, v)
			} else {
				logging.Warn("WatchVolume %s error: %v", v.Drive, err)
			}
		}
		e.mu.Lock()
		e.watching = watchingAny
		e.mu.Unlock()
		e.broadcast()
		logging.Info("using warm cached index + live watchers (watching=%v)", watchingAny)

		if len(hotReconcileVols) > 0 {
			changedAny := false
			for _, v := range hotReconcileVols {
				if watchCtx.Err() != nil {
					break
				}
				if ReconcileHotDirs(watchCtx, v, opts) {
					changedAny = true
				}
			}
			if changedAny {
				e.broadcast()
			}
		}
	})
}

func watchCtxCancel(cancel context.CancelFunc) context.CancelFunc {
	return cancel
}

// Rebuild restarts indexing from scratch with current configuration.
func (e *Engine) Rebuild(parentCtx context.Context, cfg config.Config) {
	e.mu.Lock()
	if e.scanCancel != nil {
		e.scanCancel()
	}
	e.applyConfigLocked(cfg)
	e.mu.Unlock()
	e.startScan(parentCtx)
}

// UpdateConfig updates exclusions/drives and triggers a rebuild if indexing scope changed.
func (e *Engine) UpdateConfig(parentCtx context.Context, prev, next config.Config) {
	scopeChanged := prev.IncludeHidden != next.IncludeHidden ||
		prev.IncludeSystem != next.IncludeSystem ||
		!stringSlicesEqual(prev.Drives, next.Drives) ||
		!stringSlicesEqual(prev.ExcludeDirs, next.ExcludeDirs)

	if scopeChanged {
		e.Rebuild(parentCtx, next)
	}
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (e *Engine) startScan(parentCtx context.Context) {
	e.mu.Lock()
	if e.scanCancel != nil {
		e.scanCancel()
	}
	scanCtx, cancel := context.WithCancel(parentCtx)
	e.scanCancel = cancel
	e.state = "indexing"
	e.watching = false
	e.lastError = ""
	e.scanningCounts = make(map[string][2]int)
	drives := append([]string(nil), e.driveOrder...)
	opts := e.opts
	e.mu.Unlock()

	e.broadcast()

	logging.SafeGo("index-orchestrator", func() {
		start := time.Now()

		// Mode A: Try KoiFindService Named Pipe if running.
		if pipeFile, err := connectServicePipe(); err == nil {
			logging.Info("connected to KoiFindService pipe for NTFS MFT+USN streaming")
			e.runServiceClientLoop(scanCtx, pipeFile, drives)
			return
		}

		// Mode B: Direct NTFS MFT+USN if elevated, else Mode C: Zero-Admin Two-Stage Walker + ReadDirectoryChangesW.
		opts.OnProgress = func(drive string, files, dirs int) {
			e.mu.Lock()
			e.activeDrive = drive
			e.scanningCounts[drive] = [2]int{files, dirs}
			e.mu.Unlock()
			e.broadcast()
		}

		var wg sync.WaitGroup
		usedNTFS := false
		var backendMu sync.Mutex

		for _, drive := range drives {
			d := drive
			e.mu.RLock()
			vol := e.vols[d]
			e.mu.RUnlock()
			if vol == nil {
				continue
			}

			wg.Add(1)
			logging.SafeGo("scan-"+d, func() {
				defer wg.Done()
				if e.elevated && CanAccessNTFS(d) {
					if err := EnumerateNTFS(scanCtx, vol, opts); err == nil {
						backendMu.Lock()
						usedNTFS = true
						backendMu.Unlock()
						if wErr := StartUSNTailer(scanCtx, vol, opts, e.broadcast); wErr == nil {
							e.mu.Lock()
							e.watching = true
							e.mu.Unlock()
						}
						return
					} else {
						logging.Warn("NTFS enumeration failed on %s, falling back to walker: %v", d, err)
					}
				}

				if err := WalkVolume(scanCtx, vol, opts); err != nil && scanCtx.Err() == nil {
					logging.Warn("WalkVolume %s error: %v", d, err)
					e.mu.Lock()
					e.lastError = err.Error()
					e.mu.Unlock()
				}
				if wErr := WatchVolume(scanCtx, vol, opts, e.broadcast); wErr == nil {
					WatchHotDirs(scanCtx, vol, opts, e.broadcast)
					e.mu.Lock()
					e.watching = true
					e.mu.Unlock()
				} else {
					logging.Warn("WatchVolume %s error: %v", d, wErr)
				}
			})
		}

		wg.Wait()
		if scanCtx.Err() != nil {
			return
		}

		elapsed := time.Since(start).Milliseconds()
		e.mu.Lock()
		e.state = "ready"
		e.activeDrive = ""
		e.scanningCounts = make(map[string][2]int)
		e.lastScanMs = elapsed
		if usedNTFS {
			e.backend = "ntfs"
		} else {
			e.backend = "walker"
		}
		backendName := e.backend
		e.mu.Unlock()

		volsSnapshot := e.Volumes()
		e.broadcast()
		logging.Info("index scan complete (%s) in %dms", backendName, elapsed)

		if e.cachePath != "" {
			if err := SaveCache(e.cachePath, volsSnapshot); err != nil {
				logging.Warn("failed saving index cache: %v", err)
			}
		}
		runtime.GC()
		debug.FreeOSMemory()

		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-scanCtx.Done():
				return
			case <-ticker.C:
				if e.cachePath != "" {
					_ = SaveCache(e.cachePath, e.Volumes())
				}
			}
		}
	})
}

func (e *Engine) runServiceClientLoop(ctx context.Context, pipeFile *os.File, wantedDrives []string) {
	defer pipeFile.Close()
	wanted := make(map[string]bool, len(wantedDrives))
	for _, d := range wantedDrives {
		wanted[strings.ToUpper(strings.TrimRight(d, `\`))] = true
	}

	done := make(chan struct{})
	logging.SafeGo("pipe-cancel", func() {
		select {
		case <-ctx.Done():
			_ = pipeFile.Close()
		case <-done:
		}
	})
	defer close(done)

	br := bufio.NewReaderSize(pipeFile, 256*1024)
	first := true
	start := time.Now()

	for ctx.Err() == nil {
		vols, isSnap, err := readServiceSnapshot(br)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logging.Warn("service pipe disconnected (%v), falling back to local walker", err)
			e.mu.Lock()
			e.elevated = false
			e.mu.Unlock()
			e.startScan(ctx)
			return
		}
		if !isSnap {
			continue
		}
		e.mu.Lock()
		for _, v := range vols {
			key := strings.ToUpper(strings.TrimRight(v.Drive, `\`))
			if wanted[key] {
				e.vols[key] = v
			}
		}
		e.backend = "ntfs-service"
		e.state = "ready"
		e.watching = true
		e.activeDrive = ""
		if first {
			e.lastScanMs = time.Since(start).Milliseconds()
			first = false
		}
		e.mu.Unlock()
		e.broadcast()
	}
}

// Volumes returns the current slice of active VolumeIndexes in configured drive order.
func (e *Engine) Volumes() []*VolumeIndex {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]*VolumeIndex, 0, len(e.driveOrder))
	for _, d := range e.driveOrder {
		if v, ok := e.vols[d]; ok {
			out = append(out, v)
		}
	}
	return out
}

// UpsertPath stats fullPath on disk and immediately ensures it is indexed in the matching VolumeIndex.
func (e *Engine) UpsertPath(fullPath string) (ItemMeta, error) {
	cleaned := filepath.Clean(strings.TrimSpace(fullPath))
	info, err := os.Stat(win32ToLongPath(cleaned))
	if err != nil {
		return ItemMeta{}, err
	}

	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		absPath = cleaned
	}
	volName := strings.ToUpper(filepath.VolumeName(absPath))
	name := filepath.Base(absPath)
	parentDir := filepath.Dir(absPath)
	ext := ""
	if !info.IsDir() {
		ext = strings.ToLower(filepath.Ext(name))
	}

	meta := ItemMeta{
		Path:      absPath,
		Name:      name,
		ParentDir: parentDir,
		Ext:       ext,
		Size:      info.Size(),
		ModTime:   info.ModTime().UnixNano(),
		IsDir:     info.IsDir(),
		Drive:     volName,
	}

	e.mu.RLock()
	vol := e.vols[volName]
	e.mu.RUnlock()
	if vol == nil {
		return meta, nil
	}

	rel, ok := relFromVolumeRoot(vol.RootPrefix, absPath)
	if !ok {
		return meta, nil
	}
	parentRel := filepath.Dir(rel)
	if parentRel == "." {
		parentRel = ""
	}
	modSec := uint32(0)
	if sec := info.ModTime().Unix(); sec > 0 {
		modSec = uint32(sec)
	}

	vol.mu.Lock()
	defer vol.mu.Unlock()
	parentID := vol.EnsureDirLocked(parentRel)
	if info.IsDir() {
		vol.EnsureDirLocked(rel)
	}
	if idx, ok := vol.FindEntryInDirLocked(parentID, name, info.IsDir()); ok {
		fe := &vol.Files[idx]
		fe.Size = meta.Size
		fe.ModSec = modSec
		return meta, nil
	}
	vol.AddEntryLocked(name, parentID, meta.Size, meta.ModTime, info.IsDir(), 0)
	return meta, nil
}

// StatAndCacheMeta fills Size/ModTime on disk for an indexed path if missing.
func StatAndCacheMeta(vol *VolumeIndex, idx int, fullPath string) (int64, int64) {
	info, err := os.Stat(win32ToLongPath(fullPath))
	if err != nil {
		return 0, 0
	}
	size := info.Size()
	mod := info.ModTime().UnixNano()
	modSec := uint32(0)
	if sec := info.ModTime().Unix(); sec > 0 {
		modSec = uint32(sec)
	}
	if vol != nil {
		vol.mu.Lock()
		if idx >= 0 && idx < len(vol.Files) {
			vol.Files[idx].Size = size
			vol.Files[idx].ModSec = modSec
		}
		vol.mu.Unlock()
	}
	return size, mod
}

// Stats returns a snapshot of current engine metrics & service status in O(1) time.
func (e *Engine) Stats() IndexStats {
	e.mu.RLock()
	vols := make([]*VolumeIndex, 0, len(e.driveOrder))
	for _, d := range e.driveOrder {
		if v, ok := e.vols[d]; ok {
			vols = append(vols, v)
		}
	}
	st := IndexStats{
		State:         e.state,
		Backend:       e.backend,
		IndexingDrive: e.activeDrive,
		LastScanMs:    e.lastScanMs,
		Watching:      e.watching,
		Drives:        append([]string(nil), e.driveOrder...),
		Elevated:      e.elevated,
		LastError:     e.lastError,
	}
	scanSnapshot := make(map[string][2]int, len(e.scanningCounts))
	for k, v := range e.scanningCounts {
		scanSnapshot[k] = v
	}
	e.mu.RUnlock()

	for _, v := range vols {
		if st.State == "indexing" {
			if sc, ok := scanSnapshot[v.Drive]; ok && (sc[0] > 0 || sc[1] > 0) {
				st.TotalFiles += sc[0]
				st.TotalDirs += sc[1]
				continue
			}
		}
		f, d := v.Counts()
		st.TotalFiles += f
		st.TotalDirs += d
	}
	st.ServiceInstalled, st.ServiceRunning = e.cachedServiceStatus()
	return st
}

// RefreshServiceStatus clears the SCM status cache so the next Stats() call queries live service status.
func (e *Engine) RefreshServiceStatus() {
	e.svcMu.Lock()
	e.svcCheckedAt = time.Time{}
	e.svcMu.Unlock()
}

func (e *Engine) cachedServiceStatus() (bool, bool) {
	e.svcMu.Lock()
	defer e.svcMu.Unlock()
	if time.Since(e.svcCheckedAt) > 15*time.Second {
		e.svcInstalled, e.svcRunning = ServiceStatus()
		e.svcCheckedAt = time.Now()
	}
	return e.svcInstalled, e.svcRunning
}

// FlushCache writes the current in-memory index to disk.
func (e *Engine) FlushCache() error {
	if e.cachePath == "" {
		return nil
	}
	return SaveCache(e.cachePath, e.Volumes())
}

// Subscribe returns a channel receiving IndexStats updates and an unsubscribe func.
func (e *Engine) Subscribe() (<-chan IndexStats, func()) {
	ch := make(chan IndexStats, 4)
	e.listMu.Lock()
	e.listeners[ch] = struct{}{}
	e.listMu.Unlock()
	return ch, func() {
		e.listMu.Lock()
		delete(e.listeners, ch)
		e.listMu.Unlock()
	}
}

func (e *Engine) broadcast() {
	stats := e.Stats()
	e.listMu.Lock()
	defer e.listMu.Unlock()
	for ch := range e.listeners {
		select {
		case ch <- stats:
		default:
		}
	}
}

// IsElevated reports whether the current process holds Administrator privileges.
func IsElevated() bool {
	var token windows.Token
	err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token)
	if err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}
