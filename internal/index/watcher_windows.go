package index

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"koifind/internal/logging"
)

const (
	fileActionAdded          = 1
	fileActionRemoved        = 2
	fileActionModified       = 3
	fileActionRenamedOldName = 4
	fileActionRenamedNewName = 5
)

type fileNotifyInformation struct {
	NextEntryOffset uint32
	Action          uint32
	FileNameLength  uint32
	FileName        [1]uint16
}

type hotDirTarget struct {
	absPath string
	relPath string
}

func newDebouncedNotify(ctx context.Context, fn func(), delay time.Duration) func() {
	if fn == nil {
		return func() {}
	}
	var mu sync.Mutex
	var timer *time.Timer
	return func() {
		if ctx.Err() != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if timer != nil {
			return
		}
		timer = time.AfterFunc(delay, func() {
			mu.Lock()
			timer = nil
			mu.Unlock()
			if ctx.Err() == nil {
				fn()
			}
		})
	}
}

func isNoisyWatchRelPath(relLower string) bool {
	if strings.HasPrefix(relLower, `windows\prefetch\`) ||
		strings.HasPrefix(relLower, `windows\temp\`) ||
		strings.HasPrefix(relLower, `windows\logs\`) ||
		strings.HasPrefix(relLower, `windows\softwaredistribution\`) ||
		strings.HasPrefix(relLower, `programdata\microsoft\windows defender\`) ||
		strings.HasPrefix(relLower, `programdata\microsoft\search\`) ||
		strings.HasPrefix(relLower, `appdata\local\koifind\`) ||
		strings.Contains(relLower, `\appdata\local\koifind\`) {
		return true
	}
	if strings.Contains(relLower, `\appdata\`) {
		if strings.Contains(relLower, `\cache\cache_data\`) ||
			strings.Contains(relLower, `\code cache\`) ||
			strings.Contains(relLower, `\gpucache\`) ||
			strings.Contains(relLower, `\dawncache\`) ||
			strings.Contains(relLower, `\grshadercache\`) ||
			strings.Contains(relLower, `\service worker\cachestorage\`) ||
			strings.Contains(relLower, `\blob_storage\`) ||
			strings.Contains(relLower, `\indexeddb\`) ||
			strings.Contains(relLower, `\local storage\leveldb\`) ||
			strings.Contains(relLower, `\session storage\`) {
			return true
		}
	}
	return false
}

// WatchVolume starts a ReadDirectoryChangesW watcher on vol.RootPrefix until ctx is canceled.
func WatchVolume(ctx context.Context, vol *VolumeIndex, opts WalkOptions, onDelta func()) error {
	rootPtr, err := windows.UTF16PtrFromString(vol.RootPrefix)
	if err != nil {
		return err
	}
	dirHandle, err := windows.CreateFile(
		rootPtr,
		windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return err
	}

	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(dirHandle)
		return err
	}

	matcher := newExcludeMatcher(opts.ExcludeDirs)
	notifyDelta := newDebouncedNotify(ctx, onDelta, 250*time.Millisecond)
	var pendingRenameOld string
	var overflowMu sync.Mutex
	var overflowTimer *time.Timer
	var lastReconcile time.Time
	var lastHotReconcile time.Time

	scheduleReconcile := func() {
		overflowMu.Lock()
		runHot := lastHotReconcile.IsZero() || time.Since(lastHotReconcile) >= 3*time.Second
		if runHot {
			lastHotReconcile = time.Now()
		}
		canFull := lastReconcile.IsZero() || time.Since(lastReconcile) >= 30*time.Minute
		if canFull {
			if overflowTimer != nil {
				overflowTimer.Stop()
			}
			overflowTimer = time.AfterFunc(8*time.Second, func() {
				if ctx.Err() != nil {
					return
				}
				overflowMu.Lock()
				if !lastReconcile.IsZero() && time.Since(lastReconcile) < 30*time.Minute {
					overflowMu.Unlock()
					return
				}
				lastReconcile = time.Now()
				overflowMu.Unlock()

				logging.Warn("ReadDirectoryChangesW buffer overflow on %s, running background reconcile", vol.Drive)
				_ = WalkVolume(ctx, vol, opts)
				runtime.GC()
				debug.FreeOSMemory()
				notifyDelta()
			})
		}
		overflowMu.Unlock()

		if runHot {
			logging.SafeGo("hot-reconcile-"+vol.Drive, func() {
				if ReconcileHotDirs(ctx, vol, opts) {
					notifyDelta()
				}
			})
		}
	}

	logging.SafeGo("watcher-"+vol.Drive, func() {
		defer windows.CloseHandle(ev)
		defer windows.CloseHandle(dirHandle)

		cancelDone := make(chan struct{})
		logging.SafeGo("watcher-cancel-"+vol.Drive, func() {
			select {
			case <-ctx.Done():
				_ = windows.CancelIoEx(dirHandle, nil)
				_ = windows.SetEvent(ev)
			case <-cancelDone:
			}
		})
		defer close(cancelDone)

		buf := make([]byte, 1024*1024)
		var overlapped windows.Overlapped
		const filter = windows.FILE_NOTIFY_CHANGE_FILE_NAME |
			windows.FILE_NOTIFY_CHANGE_DIR_NAME

		for ctx.Err() == nil {
			_ = windows.ResetEvent(ev)
			overlapped = windows.Overlapped{HEvent: ev}

			err := windows.ReadDirectoryChanges(
				dirHandle,
				&buf[0],
				uint32(len(buf)),
				true,
				filter,
				nil,
				&overlapped,
				0,
			)
			if err == windows.ERROR_INVALID_PARAMETER {
				if len(buf) > 256*1024 {
					buf = make([]byte, 256*1024)
					continue
				}
				if len(buf) > 64*1024 {
					buf = make([]byte, 64*1024)
					continue
				}
			}
			if err != nil && err != windows.ERROR_IO_PENDING {
				if ctx.Err() != nil {
					return
				}
				logging.Warn("ReadDirectoryChanges error on %s: %v", vol.Drive, err)
				time.Sleep(1 * time.Second)
				continue
			}

			var bytesReturned uint32
			err = windows.GetOverlappedResult(dirHandle, &overlapped, &bytesReturned, true)
			if err != nil {
				if ctx.Err() != nil || err == windows.ERROR_OPERATION_ABORTED {
					return
				}
				logging.Warn("GetOverlappedResult error on %s: %v", vol.Drive, err)
				time.Sleep(500 * time.Millisecond)
				continue
			}
			if bytesReturned == 0 {
				scheduleReconcile()
				continue
			}

			changed := false
			offset := uint32(0)
			for offset < bytesReturned {
				info := (*fileNotifyInformation)(unsafe.Pointer(&buf[offset]))
				nameBytes := info.FileNameLength
				if nameBytes > 0 && offset+12+nameBytes <= bytesReturned {
					u16 := unsafe.Slice(&info.FileName[0], nameBytes/2)
					relPath := windows.UTF16ToString(u16)
					if applyWatchEvent(vol, matcher, opts, info.Action, relPath, &pendingRenameOld) {
						changed = true
					}
				}
				if info.NextEntryOffset == 0 {
					break
				}
				offset += info.NextEntryOffset
			}

			if changed {
				notifyDelta()
			}
		}
	})

	return nil
}

func hotDirsForVolume(vol *VolumeIndex) []hotDirTarget {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	names := []string{"Downloads", "Desktop", "Documents"}
	var out []hotDirTarget
	for _, name := range names {
		abs := filepath.Join(home, name)
		info, sErr := os.Stat(abs)
		if sErr != nil || !info.IsDir() {
			continue
		}
		rel, ok := relFromVolumeRoot(vol.RootPrefix, abs)
		if !ok || rel == "" {
			continue
		}
		out = append(out, hotDirTarget{
			absPath: abs,
			relPath: strings.Trim(strings.ReplaceAll(rel, "/", `\`), `\`),
		})
	}
	return out
}

// WatchHotDirs starts dedicated lightweight ReadDirectoryChangesW watchers on high-value user folders
// (Downloads, Desktop, Documents) residing on vol.Drive so they are immune to root buffer overflows.
func WatchHotDirs(ctx context.Context, vol *VolumeIndex, opts WalkOptions, onDelta func()) {
	targets := hotDirsForVolume(vol)
	if len(targets) == 0 {
		return
	}
	matcher := newExcludeMatcher(opts.ExcludeDirs)
	notifyDelta := newDebouncedNotify(ctx, onDelta, 250*time.Millisecond)

	for _, hd := range targets {
		target := hd
		dirPtr, err := windows.UTF16PtrFromString(target.absPath)
		if err != nil {
			continue
		}
		dirHandle, err := windows.CreateFile(
			dirPtr,
			windows.FILE_LIST_DIRECTORY,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED,
			0,
		)
		if err != nil {
			logging.Warn("WatchHotDirs open %s failed: %v", target.absPath, err)
			continue
		}
		ev, err := windows.CreateEvent(nil, 1, 0, nil)
		if err != nil {
			_ = windows.CloseHandle(dirHandle)
			continue
		}

		label := filepath.Base(target.absPath)
		logging.Info("watching hot dir %s on %s", target.absPath, vol.Drive)

		logging.SafeGo("hot-watcher-"+label, func() {
			defer windows.CloseHandle(ev)
			defer windows.CloseHandle(dirHandle)

			cancelDone := make(chan struct{})
			logging.SafeGo("hot-watcher-cancel-"+label, func() {
				select {
				case <-ctx.Done():
					_ = windows.CancelIoEx(dirHandle, nil)
					_ = windows.SetEvent(ev)
				case <-cancelDone:
				}
			})
			defer close(cancelDone)

			buf := make([]byte, 64*1024)
			var overlapped windows.Overlapped
			var pendingRenameOld string
			const filter = windows.FILE_NOTIFY_CHANGE_FILE_NAME |
				windows.FILE_NOTIFY_CHANGE_DIR_NAME

			for ctx.Err() == nil {
				_ = windows.ResetEvent(ev)
				overlapped = windows.Overlapped{HEvent: ev}

				err := windows.ReadDirectoryChanges(
					dirHandle,
					&buf[0],
					uint32(len(buf)),
					true,
					filter,
					nil,
					&overlapped,
					0,
				)
				if err != nil && err != windows.ERROR_IO_PENDING {
					if ctx.Err() != nil {
						return
					}
					logging.Warn("hot dir ReadDirectoryChanges error on %s: %v", target.absPath, err)
					time.Sleep(1 * time.Second)
					continue
				}

				var bytesReturned uint32
				err = windows.GetOverlappedResult(dirHandle, &overlapped, &bytesReturned, true)
				if err != nil {
					if ctx.Err() != nil || err == windows.ERROR_OPERATION_ABORTED {
						return
					}
					logging.Warn("hot dir GetOverlappedResult error on %s: %v", target.absPath, err)
					time.Sleep(500 * time.Millisecond)
					continue
				}
				if bytesReturned == 0 {
					if reconcileSubtree(ctx, vol, opts, target.absPath, target.relPath, 2, 5000) {
						notifyDelta()
					}
					continue
				}

				changed := false
				offset := uint32(0)
				for offset < bytesReturned {
					info := (*fileNotifyInformation)(unsafe.Pointer(&buf[offset]))
					nameBytes := info.FileNameLength
					if nameBytes > 0 && offset+12+nameBytes <= bytesReturned {
						u16 := unsafe.Slice(&info.FileName[0], nameBytes/2)
						subRel := strings.Trim(strings.ReplaceAll(windows.UTF16ToString(u16), "/", `\`), `\`)
						if subRel != "" {
							relPath := target.relPath + `\` + subRel
							if applyWatchEvent(vol, matcher, opts, info.Action, relPath, &pendingRenameOld) {
								changed = true
							}
						}
					}
					if info.NextEntryOffset == 0 {
						break
					}
					offset += info.NextEntryOffset
				}

				if changed {
					notifyDelta()
				}
			}
		})
	}
}

// ReconcileHotDirs performs a fast shallow sync of Downloads, Desktop, and Documents on vol.Drive.
func ReconcileHotDirs(ctx context.Context, vol *VolumeIndex, opts WalkOptions) bool {
	targets := hotDirsForVolume(vol)
	if len(targets) == 0 {
		return false
	}
	start := time.Now()
	changed := false
	for _, hd := range targets {
		if ctx.Err() != nil {
			break
		}
		if reconcileSubtree(ctx, vol, opts, hd.absPath, hd.relPath, 2, 5000) {
			changed = true
		}
	}
	logging.Info("reconciled hot dirs on %s (%d dirs, %dms, changed=%v)", vol.Drive, len(targets), time.Since(start).Milliseconds(), changed)
	return changed
}

type dirQueueItem struct {
	abs   string
	rel   string
	depth int
}

type scannedEntry struct {
	name   string
	rel    string
	size   int64
	modSec uint32
	modNs  int64
	isDir  bool
}

func reconcileSubtree(ctx context.Context, vol *VolumeIndex, opts WalkOptions, absDir, relDir string, maxDepth, maxEntries int) bool {
	matcher := newExcludeMatcher(opts.ExcludeDirs)
	cleanRootRel := strings.Trim(strings.ReplaceAll(relDir, "/", `\`), `\`)
	queue := []dirQueueItem{{abs: absDir, rel: cleanRootRel, depth: 0}}
	totalSeen := 0
	anyChanged := false

	for len(queue) > 0 && ctx.Err() == nil && totalSeen < maxEntries {
		cur := queue[0]
		queue = queue[1:]

		dirEntries, err := os.ReadDir(win32ToLongPath(cur.abs))
		if err != nil {
			continue
		}

		complete := true
		batch := make([]scannedEntry, 0, len(dirEntries))
		seenKeys := make(map[string]struct{}, len(dirEntries))

		for _, de := range dirEntries {
			if ctx.Err() != nil {
				complete = false
				break
			}
			if totalSeen >= maxEntries {
				complete = false
				break
			}
			name := de.Name()
			entryRel := name
			if cur.rel != "" {
				entryRel = cur.rel + `\` + name
			}
			relLower := strings.ToLower(entryRel)
			nameLower := strings.ToLower(name)
			if matcher.matches(nameLower, relLower) || isNoisyWatchRelPath(relLower) {
				continue
			}

			info, iErr := de.Info()
			if iErr != nil {
				continue
			}
			if !opts.IncludeHidden || !opts.IncludeSystem {
				var attrs uint32
				if sys, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && sys != nil {
					attrs = sys.FileAttributes
				} else if p := mustUTF16Ptr(win32ToLongPath(filepath.Join(cur.abs, name))); p != nil {
					if a, aErr := windows.GetFileAttributes(p); aErr == nil {
						attrs = a
					}
				}
				if !opts.IncludeHidden && attrs&windows.FILE_ATTRIBUTE_HIDDEN != 0 {
					continue
				}
				if !opts.IncludeSystem && attrs&windows.FILE_ATTRIBUTE_SYSTEM != 0 {
					continue
				}
			}

			totalSeen++
			isDir := info.IsDir()
			modSec := uint32(0)
			if sec := info.ModTime().Unix(); sec > 0 {
				modSec = uint32(sec)
			}
			seenKeys[dirCacheKey(name, isDir)] = struct{}{}
			batch = append(batch, scannedEntry{
				name:   name,
				rel:    entryRel,
				size:   info.Size(),
				modSec: modSec,
				modNs:  info.ModTime().UnixNano(),
				isDir:  isDir,
			})

			if isDir && cur.depth < maxDepth && totalSeen < maxEntries {
				queue = append(queue, dirQueueItem{
					abs:   filepath.Join(cur.abs, name),
					rel:   entryRel,
					depth: cur.depth + 1,
				})
			}
		}

		vol.mu.Lock()
		parentID := vol.EnsureDirLocked(cur.rel)
		for i := range batch {
			item := &batch[i]
			if item.isDir {
				vol.EnsureDirLocked(item.rel)
			}
			if idx, ok := vol.FindEntryInDirLocked(parentID, item.name, item.isDir); ok {
				e := &vol.Files[idx]
				if e.Size != item.size || e.ModSec != item.modSec {
					e.Size = item.size
					e.ModSec = item.modSec
					anyChanged = true
				}
				continue
			}
			vol.AddEntryLocked(item.name, parentID, item.size, item.modNs, item.isDir, 0)
			anyChanged = true
		}

		if complete {
			m := vol.ensureDirCacheLocked(parentID)
			type staleEntry struct {
				idx   int
				isDir bool
				name  string
			}
			var stale []staleEntry
			for key, idx := range m {
				if _, ok := seenKeys[key]; ok {
					continue
				}
				if idx < 0 || idx >= len(vol.Files) || vol.Files[idx].Flags&FlagDeleted != 0 {
					continue
				}
				stale = append(stale, staleEntry{
					idx:   idx,
					isDir: vol.Files[idx].Flags&FlagIsDir != 0,
					name:  vol.NameStringLocked(idx),
				})
			}
			for _, st := range stale {
				vol.MarkDeletedLocked(st.idx)
				anyChanged = true
				if st.isDir {
					relKey := strings.ToLower(st.name)
					if cur.rel != "" {
						relKey = strings.ToLower(cur.rel) + `\` + relKey
					}
					if markDirTreeDeletedLocked(vol, relKey) {
						anyChanged = true
					}
				}
			}
		}
		vol.mu.Unlock()
	}

	return anyChanged
}

func applyWatchEvent(vol *VolumeIndex, matcher excludeMatcher, opts WalkOptions, action uint32, relPath string, pendingOld *string) bool {
	relPath = strings.Trim(strings.ReplaceAll(relPath, "/", `\`), `\`)
	if relPath == "" {
		return false
	}
	relLower := strings.ToLower(relPath)
	filtered := isNoisyWatchRelPath(relLower)
	if !filtered {
		baseName := filepath.Base(relPath)
		baseLower := strings.ToLower(baseName)
		if matcher.matches(baseLower, relLower) {
			filtered = true
		} else {
			parts := strings.Split(relLower, `\`)
			for i := 0; i < len(parts)-1; i++ {
				if matcher.exactNames[parts[i]] {
					filtered = true
					break
				}
			}
		}
	}
	if filtered {
		if action == fileActionRenamedNewName && *pendingOld != "" {
			oldRel := *pendingOld
			*pendingOld = ""
			return markDeletedRelPath(vol, oldRel)
		}
		return false
	}

	switch action {
	case fileActionRenamedOldName:
		*pendingOld = relPath
		return false
	case fileActionRenamedNewName:
		oldRel := *pendingOld
		*pendingOld = ""
		deleted := false
		if oldRel != "" {
			deleted = markDeletedRelPath(vol, oldRel)
		}
		return upsertRelPath(vol, opts, relPath) || deleted
	case fileActionAdded, fileActionModified:
		return upsertRelPath(vol, opts, relPath)
	case fileActionRemoved:
		return markDeletedRelPath(vol, relPath)
	}
	return false
}

func upsertRelPath(vol *VolumeIndex, opts WalkOptions, relPath string) bool {
	fullPath := strings.TrimRight(vol.RootPrefix, `\`) + `\` + relPath
	longPath := win32ToLongPath(fullPath)
	info, err := os.Stat(longPath)
	if err != nil && !os.IsNotExist(err) {
		time.Sleep(30 * time.Millisecond)
		info, err = os.Stat(longPath)
	}
	if err != nil {
		return false
	}
	if !opts.IncludeHidden || !opts.IncludeSystem {
		if attrs, aErr := windows.GetFileAttributes(mustUTF16Ptr(longPath)); aErr == nil {
			if !opts.IncludeHidden && attrs&windows.FILE_ATTRIBUTE_HIDDEN != 0 {
				return false
			}
			if !opts.IncludeSystem && attrs&windows.FILE_ATTRIBUTE_SYSTEM != 0 {
				return false
			}
		}
	}

	parentRel := filepath.Dir(relPath)
	if parentRel == "." {
		parentRel = ""
	}
	name := filepath.Base(relPath)
	isDir := info.IsDir()
	modSec := uint32(0)
	if sec := info.ModTime().Unix(); sec > 0 {
		modSec = uint32(sec)
	}

	vol.mu.Lock()
	defer vol.mu.Unlock()

	parentID := vol.EnsureDirLocked(parentRel)
	if isDir {
		vol.EnsureDirLocked(relPath)
	}

	if idx, ok := vol.FindEntryInDirLocked(parentID, name, isDir); ok {
		e := &vol.Files[idx]
		e.Size = info.Size()
		e.ModSec = modSec
		return true
	}

	vol.AddEntryLocked(name, parentID, info.Size(), info.ModTime().UnixNano(), isDir, 0)
	return true
}

func markDeletedRelPath(vol *VolumeIndex, relPath string) bool {
	parentRel := filepath.Dir(relPath)
	if parentRel == "." {
		parentRel = ""
	}
	parentKey := strings.ToLower(strings.Trim(parentRel, `\`))
	name := filepath.Base(relPath)
	relKey := strings.ToLower(strings.Trim(relPath, `\`))

	vol.mu.Lock()
	defer vol.mu.Unlock()

	parentID, ok := vol.FindDirLocked(parentKey)
	if !ok {
		return false
	}

	changed := false
	if idx, found := vol.FindEntryInDirLocked(parentID, name, false); found {
		vol.MarkDeletedLocked(idx)
		changed = true
	}
	deletedDir := false
	if idx, found := vol.FindEntryInDirLocked(parentID, name, true); found {
		vol.MarkDeletedLocked(idx)
		changed = true
		deletedDir = true
	}

	_, inDirMap := vol.DirByPath[relKey]
	if deletedDir || inDirMap {
		if markDirTreeDeletedLocked(vol, relKey) {
			changed = true
		}
	}

	return changed
}

func markDirTreeDeletedLocked(vol *VolumeIndex, relKey string) bool {
	removedDirID, isDir := vol.FindDirLocked(relKey)
	if !isDir {
		return false
	}
	delete(vol.DirByPath, relKey)
	prefix := relKey + `\`
	for k := range vol.DirByPath {
		if strings.HasPrefix(k, prefix) {
			delete(vol.DirByPath, k)
		}
	}
	removedIDs := map[int32]bool{removedDirID: true}
	// Collect descendant DirNode IDs in topological order (parentID < childID in Dirs, plus pass for out-of-order).
	for pass := 0; pass < 2; pass++ {
		for i := 1; i < len(vol.Dirs); i++ {
			if removedIDs[vol.Dirs[i].ParentID] {
				removedIDs[vol.Dirs[i].ID] = true
			}
		}
	}
	for id := range removedIDs {
		vol.EvictDirCacheLocked(id)
	}
	changed := false
	for i := range vol.Files {
		if vol.Files[i].Flags&FlagDeleted == 0 && removedIDs[vol.Files[i].ParentID] {
			vol.MarkDeletedLocked(i)
			changed = true
		}
	}
	return changed
}

func mustUTF16Ptr(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}
