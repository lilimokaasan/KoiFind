package index

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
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
	var pendingRenameOld string
	var overflowMu sync.Mutex
	var overflowTimer *time.Timer
	var lastReconcile time.Time

	scheduleReconcile := func() {
		overflowMu.Lock()
		defer overflowMu.Unlock()
		if !lastReconcile.IsZero() && time.Since(lastReconcile) < 30*time.Minute {
			return
		}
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
			if onDelta != nil {
				onDelta()
			}
		})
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

		buf := make([]byte, 256*1024)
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
			if err == windows.ERROR_INVALID_PARAMETER && len(buf) > 64*1024 {
				buf = make([]byte, 64*1024)
				continue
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

			if changed && onDelta != nil {
				onDelta()
			}
		}
	})

	return nil
}

func applyWatchEvent(vol *VolumeIndex, matcher excludeMatcher, opts WalkOptions, action uint32, relPath string, pendingOld *string) bool {
	relPath = strings.Trim(strings.ReplaceAll(relPath, "/", `\`), `\`)
	if relPath == "" {
		return false
	}
	relLower := strings.ToLower(relPath)
	baseName := filepath.Base(relPath)
	baseLower := strings.ToLower(baseName)
	if matcher.matches(baseLower, relLower) {
		return false
	}
	parts := strings.Split(relLower, `\`)
	for i := 0; i < len(parts)-1; i++ {
		if matcher.exactNames[parts[i]] {
			return false
		}
	}

	switch action {
	case fileActionRenamedOldName:
		*pendingOld = relPath
		return false
	case fileActionRenamedNewName:
		oldRel := *pendingOld
		*pendingOld = ""
		if oldRel != "" {
			markDeletedRelPath(vol, oldRel)
		}
		return upsertRelPath(vol, opts, relPath)
	case fileActionAdded, fileActionModified:
		return upsertRelPath(vol, opts, relPath)
	case fileActionRemoved:
		return markDeletedRelPath(vol, relPath)
	}
	return false
}

func upsertRelPath(vol *VolumeIndex, opts WalkOptions, relPath string) bool {
	fullPath := strings.TrimRight(vol.RootPrefix, `\`) + `\` + relPath
	info, err := os.Stat(win32ToLongPath(fullPath))
	if err != nil {
		return false
	}
	if !opts.IncludeHidden || !opts.IncludeSystem {
		if attrs, aErr := windows.GetFileAttributes(mustUTF16Ptr(win32ToLongPath(fullPath))); aErr == nil {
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

	for i := range vol.Files {
		e := &vol.Files[i]
		if e.Flags&FlagDeleted != 0 || e.ParentID != parentID || (e.Flags&FlagIsDir != 0) != isDir {
			continue
		}
		if strings.EqualFold(vol.NameStringLocked(i), name) {
			e.Size = info.Size()
			e.ModSec = modSec
			return true
		}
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
	for i := range vol.Files {
		e := &vol.Files[i]
		if e.Flags&FlagDeleted == 0 && e.ParentID == parentID && strings.EqualFold(vol.NameStringLocked(i), name) {
			vol.MarkDeletedLocked(i)
			changed = true
		}
	}

	if removedDirID, isDir := vol.FindDirLocked(relKey); isDir {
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
		for i := range vol.Files {
			if vol.Files[i].Flags&FlagDeleted == 0 && removedIDs[vol.Files[i].ParentID] {
				vol.MarkDeletedLocked(i)
				changed = true
			}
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
