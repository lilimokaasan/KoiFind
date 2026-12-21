package index

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"koifind/internal/logging"
)

const (
	findExInfoBasic       = 1
	findExSearchNameMatch = 0
	findFirstExLargeFetch = 2
)

var (
	modKernel32         = windows.NewLazySystemDLL("kernel32.dll")
	procFindFirstFileEx = modKernel32.NewProc("FindFirstFileExW")
	procFindNextFile    = modKernel32.NewProc("FindNextFileW")
)

// WalkOptions controls walker behavior.
type WalkOptions struct {
	ExcludeDirs   []string
	IncludeHidden bool
	IncludeSystem bool
	OnProgress    func(drive string, files, dirs int)
}

type walkTask struct {
	absPath string
	relPath string
	dirID   int32
	depth   int
}

type localEntry struct {
	parentID int32
	name     string
	ext      string
	size     int64
	modSec   uint32
	isDir    bool
}

type excludeMatcher struct {
	exactNames map[string]bool
	relPaths   []string
}

func newExcludeMatcher(excludes []string) excludeMatcher {
	m := excludeMatcher{
		exactNames: make(map[string]bool),
	}
	for _, ex := range excludes {
		clean := strings.ToLower(strings.Trim(strings.ReplaceAll(ex, "/", `\`), `\`))
		if clean == "" {
			continue
		}
		if strings.Contains(clean, `\`) {
			m.relPaths = append(m.relPaths, clean)
		} else {
			m.exactNames[clean] = true
		}
	}
	return m
}

func (m excludeMatcher) matches(nameLower, relLower string) bool {
	if m.exactNames[nameLower] {
		return true
	}
	for _, rp := range m.relPaths {
		if relLower == rp ||
			strings.HasPrefix(relLower, rp+`\`) ||
			strings.HasSuffix(relLower, `\`+rp) ||
			strings.Contains(relLower, `\`+rp+`\`) {
			return true
		}
	}
	return false
}

// win32ToLongPath adds \\?\ prefix when needed for long paths.
func win32ToLongPath(p string) string {
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\\.\`) {
		return p
	}
	if len(p) >= 240 {
		if strings.HasPrefix(p, `\\`) {
			return `\\?\UNC\` + strings.TrimPrefix(p, `\\`)
		}
		return `\\?\` + p
	}
	return p
}

func findFirstFast(pattern string, data *windows.Win32finddata) (windows.Handle, error) {
	patPtr, err := windows.UTF16PtrFromString(pattern)
	if err != nil {
		return windows.InvalidHandle, err
	}
	r0, _, e1 := procFindFirstFileEx.Call(
		uintptr(unsafe.Pointer(patPtr)),
		uintptr(findExInfoBasic),
		uintptr(unsafe.Pointer(data)),
		uintptr(findExSearchNameMatch),
		0,
		uintptr(findFirstExLargeFetch),
	)
	h := windows.Handle(r0)
	if h == windows.InvalidHandle || h == 0 {
		if e1 != nil && e1 != windows.ERROR_SUCCESS {
			return windows.InvalidHandle, e1
		}
		return windows.InvalidHandle, windows.ERROR_FILE_NOT_FOUND
	}
	return h, nil
}

func findNextFast(h windows.Handle, data *windows.Win32finddata) error {
	r0, _, e1 := procFindNextFile.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(data)),
	)
	if r0 == 0 {
		if e1 != nil {
			return e1
		}
		return windows.ERROR_NO_MORE_FILES
	}
	return nil
}

func stage1PriorityRank(rel string) int {
	low := strings.ToLower(rel)
	switch {
	case strings.Contains(low, "workspace") || strings.Contains(low, "project") || strings.Contains(low, "koimoe"):
		return 0
	case low == "users" || strings.HasPrefix(low, `users\`):
		return 1
	case strings.Contains(low, "desktop") || strings.Contains(low, "download") || strings.Contains(low, "document") || strings.Contains(low, "code") || strings.Contains(low, "dev"):
		return 2
	case strings.HasPrefix(low, "windows") || strings.HasPrefix(low, "programdata") || strings.Contains(low, "steamlibrary") || strings.Contains(low, "chiffon"):
		return 4
	default:
		return 3
	}
}

// WalkVolume performs a two-stage parallel scan of vol.RootPrefix directly into a pointer-free byte-slab arena.
func WalkVolume(ctx context.Context, vol *VolumeIndex, opts WalkOptions) error {
	rootPrefix := vol.RootPrefix
	matcher := newExcludeMatcher(opts.ExcludeDirs)

	volByte := byte(0)
	if len(vol.Drive) > 0 {
		volByte = vol.Drive[0]
	}

	var (
		mu       sync.Mutex
		nameBlob = make([]byte, 0, 64*1024)
		extTable = []string{""}
		extMap   = map[string]uint16{"": 0}
		dirs     = []DirNode{{ID: 0, ParentID: -1}}
		files    = make([]FileRec, 0, 8192)

		fileCount atomic.Int64
		dirCount  atomic.Int64
	)

	// Small map used only for Stage 1 root dedup (discarded before Stage 2).
	stage1DirIDs := map[string]int32{"": 0}

	ensureRelDirStage1 := func(relDir string) int32 {
		relDir = strings.Trim(strings.ReplaceAll(relDir, "/", `\`), `\`)
		if relDir == "" {
			return 0
		}
		lower := strings.ToLower(relDir)
		if id, ok := stage1DirIDs[lower]; ok {
			return id
		}
		parts := strings.Split(relDir, `\`)
		lowerParts := strings.Split(lower, `\`)
		parentID := int32(0)
		var acc strings.Builder
		for i, p := range parts {
			if i > 0 {
				acc.WriteByte('\\')
			}
			acc.WriteString(lowerParts[i])
			key := acc.String()
			if existing, ok := stage1DirIDs[key]; ok {
				parentID = existing
				continue
			}
			off, n, _ := appendNameToBlob(&nameBlob, p)
			id := int32(len(dirs))
			dirs = append(dirs, DirNode{
				ID:       id,
				ParentID: parentID,
				NameOff:  off,
				NameLen:  n,
			})
			stage1DirIDs[key] = id
			parentID = id
		}
		return parentID
	}

	commitDirEntries := func(task walkTask, local []localEntry, pendingDirs []struct {
		name     string
		relChild string
	}, recordStage1 bool) []walkTask {
		mu.Lock()
		defer mu.Unlock()

		var subdirs []walkTask
		for _, pd := range pendingDirs {
			var childID int32
			if recordStage1 {
				key := strings.ToLower(pd.relChild)
				if existing, ok := stage1DirIDs[key]; ok {
					childID = existing
				} else {
					off, n, _ := appendNameToBlob(&nameBlob, pd.name)
					childID = int32(len(dirs))
					dirs = append(dirs, DirNode{
						ID:       childID,
						ParentID: task.dirID,
						NameOff:  off,
						NameLen:  n,
					})
					stage1DirIDs[key] = childID
				}
			} else {
				off, n, _ := appendNameToBlob(&nameBlob, pd.name)
				childID = int32(len(dirs))
				dirs = append(dirs, DirNode{
					ID:       childID,
					ParentID: task.dirID,
					NameOff:  off,
					NameLen:  n,
				})
			}
			subdirs = append(subdirs, walkTask{
				absPath: strings.TrimRight(task.absPath, `\`) + `\` + pd.name,
				relPath: pd.relChild,
				dirID:   childID,
				depth:   task.depth + 1,
			})
		}

		for _, e := range local {
			off, n, ascii := appendNameToBlob(&nameBlob, e.name)
			var flags uint8
			var extID uint16
			if e.isDir {
				flags |= FlagIsDir
			} else {
				extID = internExtInTable(&extTable, extMap, e.ext)
			}
			if ascii {
				flags |= FlagASCII
			}
			files = append(files, FileRec{
				NameOff:  off,
				NameLen:  n,
				ExtID:    extID,
				ParentID: e.parentID,
				ModSec:   e.modSec,
				Size:     e.size,
				Flags:    flags,
				Volume:   volByte,
			})
		}
		return subdirs
	}

	scanSingleDir := func(task walkTask, descend bool, recordStage1 bool) []walkTask {
		if ctx.Err() != nil {
			return nil
		}
		pattern := win32ToLongPath(strings.TrimRight(task.absPath, `\`) + `\*`)
		var fd windows.Win32finddata
		h, err := findFirstFast(pattern, &fd)
		if err != nil {
			return nil
		}
		defer windows.FindClose(h)

		var localEntries []localEntry
		var pendingDirs []struct {
			name     string
			relChild string
		}
		taskRelLower := strings.ToLower(task.relPath)

		for {
			if ctx.Err() != nil {
				break
			}
			name := windows.UTF16ToString(fd.FileName[:])
			if name != "." && name != ".." && name != "" {
				attrs := fd.FileAttributes
				isHidden := attrs&windows.FILE_ATTRIBUTE_HIDDEN != 0
				isSystem := attrs&windows.FILE_ATTRIBUTE_SYSTEM != 0
				isReparse := attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
				isDir := attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0

				if (opts.IncludeHidden || !isHidden) && (opts.IncludeSystem || !isSystem) {
					nameLower := strings.ToLower(name)
					relChild := name
					relChildLower := nameLower
					if task.relPath != "" {
						relChild = task.relPath + `\` + name
						relChildLower = taskRelLower + `\` + nameLower
					}

					if !matcher.matches(nameLower, relChildLower) {
						var modSec uint32
						if ns := fd.LastWriteTime.Nanoseconds(); ns > 0 {
							modSec = uint32(ns / int64(time.Second))
						}
						if isDir {
							dirCount.Add(1)
							localEntries = append(localEntries, localEntry{
								parentID: task.dirID,
								name:     name,
								modSec:   modSec,
								isDir:    true,
							})
							// Never traverse reparse points (symlinks/junctions) to avoid cycles.
							if descend && !isReparse {
								pendingDirs = append(pendingDirs, struct {
									name     string
									relChild string
								}{name: name, relChild: relChild})
							}
						} else {
							fileCount.Add(1)
							size := (int64(fd.FileSizeHigh) << 32) | int64(fd.FileSizeLow)
							localEntries = append(localEntries, localEntry{
								parentID: task.dirID,
								name:     name,
								ext:      strings.ToLower(filepath.Ext(name)),
								size:     size,
								modSec:   modSec,
								isDir:    false,
							})
						}
					}
				}
			}
			if err := findNextFast(h, &fd); err != nil {
				break
			}
		}

		if len(localEntries) == 0 && len(pendingDirs) == 0 {
			return nil
		}
		return commitDirEntries(task, localEntries, pendingDirs, recordStage1)
	}

	publishClonedSnapshot := func() {
		mu.Lock()
		cBlob := append([]byte(nil), nameBlob...)
		cExt := append([]string(nil), extTable...)
		cExtMap := make(map[string]uint16, len(extMap))
		for k, v := range extMap {
			cExtMap[k] = v
		}
		cDirs := append([]DirNode(nil), dirs...)
		cFiles := append([]FileRec(nil), files...)
		af := int(fileCount.Load())
		ad := int(dirCount.Load())
		mu.Unlock()

		vol.SnapshotSwap(cBlob, cExt, cExtMap, cDirs, cFiles, nil, map[string]int32{"": 0}, nil, nil, af, ad, 0, 0, "walker")
	}

	// Stage 1: Fast prioritized breadth-first pass across user folders + top 4 directory levels.
	stage1Start := time.Now()
	stage1Visited := map[string]bool{"": true}
	var stage2Queue []walkTask

	// Scan drive root first (depth 0), then sort root folders so workspace/user folders come first!
	bfsQueue := scanSingleDir(walkTask{absPath: rootPrefix, relPath: "", dirID: 0, depth: 0}, true, true)
	sort.SliceStable(bfsQueue, func(i, j int) bool {
		return stage1PriorityRank(bfsQueue[i].relPath) < stage1PriorityRank(bfsQueue[j].relPath)
	})

	// Seed priority user folders if on this drive.
	var priorityTasks []walkTask
	for _, absDir := range priorityPathsForVolume(rootPrefix) {
		rel, ok := relFromVolumeRoot(rootPrefix, absDir)
		if !ok {
			continue
		}
		relLower := strings.ToLower(rel)
		if stage1Visited[relLower] {
			continue
		}
		info, err := os.Stat(absDir)
		if err != nil || !info.IsDir() {
			continue
		}
		mu.Lock()
		dirID := ensureRelDirStage1(rel)
		mu.Unlock()
		stage1Visited[relLower] = true
		priorityTasks = append(priorityTasks, walkTask{
			absPath: absDir,
			relPath: rel,
			dirID:   dirID,
			depth:   2,
		})
	}

	for len(priorityTasks) > 0 && ctx.Err() == nil {
		if fileCount.Load()+dirCount.Load() > 25000 || time.Since(stage1Start) > 900*time.Millisecond {
			stage2Queue = append(stage2Queue, priorityTasks...)
			break
		}
		cur := priorityTasks[0]
		priorityTasks = priorityTasks[1:]
		subs := scanSingleDir(cur, true, true)
		for _, sub := range subs {
			k := strings.ToLower(sub.relPath)
			if !stage1Visited[k] {
				stage1Visited[k] = true
				priorityTasks = append(priorityTasks, sub)
			}
		}
	}

	// Level-by-level BFS across prioritized root dirs up to depth 4 (capped at 50k items or 2.0s).
	for len(bfsQueue) > 0 && ctx.Err() == nil {
		cur := bfsQueue[0]
		bfsQueue = bfsQueue[1:]
		k := strings.ToLower(cur.relPath)
		if stage1Visited[k] {
			continue
		}
		if cur.depth > 4 || fileCount.Load()+dirCount.Load() > 50000 || time.Since(stage1Start) > 2000*time.Millisecond {
			stage1Visited[k] = true
			stage2Queue = append(stage2Queue, cur)
			continue
		}
		stage1Visited[k] = true
		subs := scanSingleDir(cur, true, true)
		sort.SliceStable(subs, func(i, j int) bool {
			return stage1PriorityRank(subs[i].relPath) < stage1PriorityRank(subs[j].relPath)
		})
		for _, sub := range subs {
			subKey := strings.ToLower(sub.relPath)
			if stage1Visited[subKey] {
				continue
			}
			if sub.depth <= 4 {
				bfsQueue = append(bfsQueue, sub)
			} else {
				stage1Visited[subKey] = true
				stage2Queue = append(stage2Queue, sub)
			}
		}
	}
	for _, rem := range bfsQueue {
		k := strings.ToLower(rem.relPath)
		if !stage1Visited[k] {
			stage1Visited[k] = true
			stage2Queue = append(stage2Queue, rem)
		}
	}

	// Deduplicate Stage 2 queue against Stage 1 directories that were already expanded.
	// Release stage1Visited and stage1DirIDs immediately before Stage 2!
	stage1Visited = nil
	stage1DirIDs = nil

	vol.RLock()
	hasExisting := len(vol.Files) > 0
	vol.RUnlock()

	// Publish Stage 1 snapshot immediately on cold start (don't clobber a warm cache with a partial snapshot).
	if !hasExisting {
		publishClonedSnapshot()
	}
	if opts.OnProgress != nil {
		opts.OnProgress(vol.Drive, int(fileCount.Load()), int(dirCount.Load()))
	}

	// Stage 2: Parallel worker pool (tree walk — no visited map needed!).
	workers := runtime.NumCPU()
	if workers > 4 {
		workers = 4
	}
	if workers < 2 {
		workers = 2
	}

	var (
		qMu          sync.Mutex
		qCond        = sync.NewCond(&qMu)
		active       int
		lastEmit     = time.Now()
		publishedMid = false
	)

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		logging.SafeGo("walk-worker", func() {
			defer wg.Done()
			for {
				qMu.Lock()
				for len(stage2Queue) == 0 && active > 0 && ctx.Err() == nil {
					qCond.Wait()
				}
				if (len(stage2Queue) == 0 && active == 0) || ctx.Err() != nil {
					qMu.Unlock()
					return
				}
				task := stage2Queue[len(stage2Queue)-1]
				stage2Queue = stage2Queue[:len(stage2Queue)-1]
				active++
				qMu.Unlock()

				subs := scanSingleDir(task, true, false)

				qMu.Lock()
				if len(subs) > 0 {
					stage2Queue = append(stage2Queue, subs...)
				}
				active--
				totalNow := fileCount.Load() + dirCount.Load()
				needMid := !publishedMid && totalNow >= 150000
				if needMid {
					publishedMid = true
				}
				shouldEmit := opts.OnProgress != nil && time.Since(lastEmit) > 400*time.Millisecond
				if shouldEmit {
					lastEmit = time.Now()
				}
				qCond.Broadcast()
				qMu.Unlock()

				if needMid && !hasExisting {
					publishClonedSnapshot()
				}
				if shouldEmit {
					opts.OnProgress(vol.Drive, int(fileCount.Load()), int(dirCount.Load()))
				}
			}
		})
	}

	doneCh := make(chan struct{})
	logging.SafeGo("walk-cancel-watch", func() {
		select {
		case <-ctx.Done():
			qMu.Lock()
			qCond.Broadcast()
			qMu.Unlock()
		case <-doneCh:
		}
	})
	wg.Wait()
	close(doneCh)

	if ctx.Err() != nil {
		return ctx.Err()
	}

	// Zero-copy final swap!
	vol.SnapshotSwap(
		nameBlob,
		extTable,
		extMap,
		dirs,
		files,
		nil,
		map[string]int32{"": 0},
		nil,
		nil,
		int(fileCount.Load()),
		int(dirCount.Load()),
		0,
		0,
		"walker",
	)
	if opts.OnProgress != nil {
		opts.OnProgress(vol.Drive, int(fileCount.Load()), int(dirCount.Load()))
	}
	return nil
}

func priorityPathsForVolume(rootPrefix string) []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, sub := range []string{"Desktop", "Downloads", "Documents", "Pictures", "Videos", "Music"} {
			paths = append(paths, filepath.Join(home, sub))
		}
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		paths = append(paths, filepath.Join(appData, `Microsoft\Windows\Start Menu\Programs`))
	}
	if progData := os.Getenv("ProgramData"); progData != "" {
		paths = append(paths, filepath.Join(progData, `Microsoft\Windows\Start Menu\Programs`))
	}
	if pub := os.Getenv("PUBLIC"); pub != "" {
		paths = append(paths, filepath.Join(pub, "Desktop"))
	}
	_ = rootPrefix
	return paths
}

func relFromVolumeRoot(rootPrefix, absPath string) (string, bool) {
	rp := strings.TrimRight(rootPrefix, `\`) + `\`
	if len(absPath) <= len(rp) {
		return "", false
	}
	if !strings.EqualFold(absPath[:len(rp)], rp) {
		return "", false
	}
	return strings.Trim(absPath[len(rp):], `\`), true
}
