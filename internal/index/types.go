package index

import (
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	FlagIsDir   uint8 = 1 << 0
	FlagDeleted uint8 = 1 << 1
	FlagASCII   uint8 = 1 << 2
)

// DirNode represents a pointer-free directory record inside a VolumeIndex.
// ParentID == -1 indicates the drive root (ID == 0).
type DirNode struct {
	ID       int32
	ParentID int32
	NameOff  uint32
	NameLen  uint16
	FRN      uint64
}

// FileRec represents a pointer-free 32-byte file or directory record in memory.
type FileRec struct {
	NameOff  uint32
	NameLen  uint16
	ExtID    uint16
	ParentID int32
	ModSec   uint32
	Size     int64
	Flags    uint8
	Volume   byte
	_        [6]byte
}

// VolumeIndex stores all indexed directories and files for a single drive using a pointer-free byte-slab arena.
type VolumeIndex struct {
	mu           sync.RWMutex
	Drive        string // e.g. "C:"
	RootPrefix   string // e.g. "C:\"
	NameBlob     []byte
	ExtTable     []string
	ExtMap       map[string]uint16
	Dirs         []DirNode
	Files        []FileRec
	FRNs         []uint64 // parallel slice populated when using NTFS MFT/USN
	DirByPath    map[string]int32
	FRNToDir     map[uint64]int32
	FRNToFile    map[uint64]int32
	ActiveFiles   int
	ActiveDirs    int
	USNJournalID  uint64
	LastUSN       int64
	Source        string
	Generation    uint64
	dirEntryCache map[int32]map[string]int
}

const maxCachedDirs = 256

func equalFoldBytesString(b []byte, lowerTarget string) bool {
	if len(b) != len(lowerTarget) {
		nonASCII := false
		for i := 0; i < len(b); i++ {
			if b[i] >= 0x80 {
				nonASCII = true
				break
			}
		}
		if !nonASCII {
			for i := 0; i < len(lowerTarget); i++ {
				if lowerTarget[i] >= 0x80 {
					nonASCII = true
					break
				}
			}
		}
		if !nonASCII {
			return false
		}
		return strings.EqualFold(string(b), lowerTarget)
	}
	for i := 0; i < len(b); i++ {
		c1 := b[i]
		c2 := lowerTarget[i]
		if c1 >= 0x80 || c2 >= 0x80 {
			return strings.EqualFold(string(b), lowerTarget)
		}
		if c1 >= 'A' && c1 <= 'Z' {
			c1 += 'a' - 'A'
		}
		if c2 >= 'A' && c2 <= 'Z' {
			c2 += 'a' - 'A'
		}
		if c1 != c2 {
			return false
		}
	}
	return true
}

func dirCacheKey(name string, isDir bool) string {
	if isDir {
		return "d:" + strings.ToLower(name)
	}
	return "f:" + strings.ToLower(name)
}

func (v *VolumeIndex) ensureDirCacheLocked(parentID int32) map[string]int {
	if v.dirEntryCache != nil {
		if m, ok := v.dirEntryCache[parentID]; ok {
			return m
		}
	}
	if v.dirEntryCache == nil || len(v.dirEntryCache) >= maxCachedDirs {
		v.dirEntryCache = make(map[int32]map[string]int, 16)
	}
	m := make(map[string]int)
	for i := range v.Files {
		e := &v.Files[i]
		if e.Flags&FlagDeleted != 0 || e.ParentID != parentID {
			continue
		}
		key := dirCacheKey(v.NameStringLocked(i), e.Flags&FlagIsDir != 0)
		m[key] = i
	}
	v.dirEntryCache[parentID] = m
	return m
}

// FindEntryInDirLocked returns the index of an active entry with the given name and type in parentID in O(1) amortized time.
// Caller must hold v.mu.Lock().
func (v *VolumeIndex) FindEntryInDirLocked(parentID int32, name string, isDir bool) (int, bool) {
	m := v.ensureDirCacheLocked(parentID)
	key := dirCacheKey(name, isDir)
	idx, ok := m[key]
	if !ok {
		return -1, false
	}
	if idx < 0 || idx >= len(v.Files) || v.Files[idx].Flags&FlagDeleted != 0 {
		delete(m, key)
		return -1, false
	}
	return idx, true
}

// EvictDirCacheLocked removes dirID from the per-directory lookup cache. Caller must hold v.mu.Lock().
func (v *VolumeIndex) EvictDirCacheLocked(dirID int32) {
	if v.dirEntryCache != nil {
		delete(v.dirEntryCache, dirID)
	}
}

// NewVolumeIndex initializes an empty VolumeIndex for drive/root.
func NewVolumeIndex(drive string) *VolumeIndex {
	rootPrefix := normalizeRootPrefix(drive)
	cleanDrive := strings.TrimRight(rootPrefix, `\`)
	return &VolumeIndex{
		Drive:      cleanDrive,
		RootPrefix: rootPrefix,
		NameBlob:   make([]byte, 0, 4096),
		ExtTable:   []string{""},
		ExtMap:     map[string]uint16{"": 0},
		Dirs: []DirNode{
			{ID: 0, ParentID: -1},
		},
		DirByPath: map[string]int32{"": 0},
		FRNToDir:  make(map[uint64]int32),
		FRNToFile: make(map[uint64]int32),
		Source:    "empty",
	}
}

func normalizeRootPrefix(drive string) string {
	d := strings.TrimSpace(strings.ReplaceAll(drive, "/", `\`))
	d = strings.TrimRight(d, `\`)
	if len(d) == 2 && d[1] == ':' {
		return strings.ToUpper(d) + `\`
	}
	return d + `\`
}

// IsASCIIString reports whether s contains only 7-bit ASCII bytes.
func IsASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func appendNameToBlob(blob *[]byte, name string) (uint32, uint16, bool) {
	if len(name) > 65535 {
		name = name[:65535]
	}
	off := uint32(len(*blob))
	*blob = append(*blob, name...)
	return off, uint16(len(name)), IsASCIIString(name)
}

func internExtInTable(table *[]string, extMap map[string]uint16, ext string) uint16 {
	if ext == "" {
		return 0
	}
	if id, ok := extMap[ext]; ok {
		return id
	}
	if len(*table) >= 65535 {
		return 0
	}
	id := uint16(len(*table))
	*table = append(*table, ext)
	extMap[ext] = id
	return id
}

// AppendNameLocked appends name to NameBlob. Caller must hold v.mu.Lock().
func (v *VolumeIndex) AppendNameLocked(name string) (uint32, uint16, bool) {
	return appendNameToBlob(&v.NameBlob, name)
}

// InternExtLocked interns a lowercase extension (including dot). Caller must hold v.mu.Lock().
func (v *VolumeIndex) InternExtLocked(ext string) uint16 {
	if v.ExtMap == nil {
		v.ExtMap = map[string]uint16{"": 0}
	}
	if len(v.ExtTable) == 0 {
		v.ExtTable = []string{""}
	}
	return internExtInTable(&v.ExtTable, v.ExtMap, ext)
}

// NameBytesLocked returns the raw UTF-8 slice for Files[idx] without allocating. Caller must hold RLock.
func (v *VolumeIndex) NameBytesLocked(idx int) []byte {
	e := &v.Files[idx]
	start := int(e.NameOff)
	end := start + int(e.NameLen)
	if start < 0 || end > len(v.NameBlob) {
		return nil
	}
	return v.NameBlob[start:end]
}

// NameStringLocked returns the filename string for Files[idx]. Caller must hold RLock.
func (v *VolumeIndex) NameStringLocked(idx int) string {
	return string(v.NameBytesLocked(idx))
}

// ExtLocked returns the lowercase extension string for Files[idx]. Caller must hold RLock.
func (v *VolumeIndex) ExtLocked(idx int) string {
	id := int(v.Files[idx].ExtID)
	if id <= 0 || id >= len(v.ExtTable) {
		return ""
	}
	return v.ExtTable[id]
}

// DirNameLocked returns the single segment directory name for dirID. Caller must hold RLock.
func (v *VolumeIndex) DirNameLocked(dirID int32) string {
	if dirID <= 0 || int(dirID) >= len(v.Dirs) {
		return ""
	}
	d := &v.Dirs[dirID]
	start := int(d.NameOff)
	end := start + int(d.NameLen)
	if start < 0 || end > len(v.NameBlob) {
		return ""
	}
	return string(v.NameBlob[start:end])
}

// FindDirLocked resolves a relative directory path using DirByPath cache or DirNode traversal.
// Caller must hold v.mu.Lock().
func (v *VolumeIndex) FindDirLocked(relDir string) (int32, bool) {
	relDir = strings.Trim(strings.ReplaceAll(relDir, "/", `\`), `\`)
	if relDir == "" {
		return 0, true
	}
	if v.DirByPath == nil {
		v.DirByPath = map[string]int32{"": 0}
	}
	lower := strings.ToLower(relDir)
	if id, ok := v.DirByPath[lower]; ok {
		return id, true
	}

	parts := strings.Split(lower, `\`)
	curParent := int32(0)
	var acc strings.Builder
	for i, seg := range parts {
		if i > 0 {
			acc.WriteByte('\\')
		}
		acc.WriteString(seg)
		key := acc.String()
		if id, ok := v.DirByPath[key]; ok {
			curParent = id
			continue
		}
		foundID := int32(-1)
		for j := 1; j < len(v.Dirs); j++ {
			d := &v.Dirs[j]
			if d.ParentID != curParent {
				continue
			}
			start := int(d.NameOff)
			end := start + int(d.NameLen)
			if start >= 0 && end <= len(v.NameBlob) && equalFoldBytesString(v.NameBlob[start:end], seg) {
				foundID = d.ID
				break
			}
		}
		if foundID < 0 {
			return -1, false
		}
		v.DirByPath[key] = foundID
		curParent = foundID
	}
	return curParent, true
}

// EnsureDirLocked ensures a relative directory path exists in Dirs and returns its ID.
// Caller must hold v.mu.Lock().
func (v *VolumeIndex) EnsureDirLocked(relDir string) int32 {
	relDir = strings.Trim(strings.ReplaceAll(relDir, "/", `\`), `\`)
	if relDir == "" {
		return 0
	}
	if id, ok := v.FindDirLocked(relDir); ok {
		return id
	}

	lower := strings.ToLower(relDir)
	parts := strings.Split(relDir, `\`)
	lowerParts := strings.Split(lower, `\`)
	parentID := int32(0)
	var accLower strings.Builder
	for i, part := range parts {
		if i > 0 {
			accLower.WriteByte('\\')
		}
		accLower.WriteString(lowerParts[i])
		key := accLower.String()
		if existing, ok := v.FindDirLocked(key); ok {
			parentID = existing
			continue
		}
		off, n, _ := v.AppendNameLocked(part)
		newID := int32(len(v.Dirs))
		v.Dirs = append(v.Dirs, DirNode{
			ID:       newID,
			ParentID: parentID,
			NameOff:  off,
			NameLen:  n,
		})
		v.DirByPath[key] = newID
		parentID = newID
	}
	return parentID
}

// DirPathLocked reconstructs the full directory path for dirID. Caller must hold at least RLock.
func (v *VolumeIndex) DirPathLocked(dirID int32) string {
	if dirID <= 0 || int(dirID) >= len(v.Dirs) {
		return v.RootPrefix
	}
	var parts [48]string
	n := 0
	cur := dirID
	for steps := 0; cur > 0 && int(cur) < len(v.Dirs) && steps < 128; steps++ {
		node := &v.Dirs[cur]
		if n < len(parts) {
			start := int(node.NameOff)
			end := start + int(node.NameLen)
			if start >= 0 && end <= len(v.NameBlob) {
				parts[n] = string(v.NameBlob[start:end])
				n++
			}
		} else {
			break
		}
		cur = node.ParentID
	}
	if n == 0 {
		return v.RootPrefix
	}
	var sb strings.Builder
	sb.Grow(len(v.RootPrefix) + n*16)
	sb.WriteString(v.RootPrefix)
	for i := n - 1; i >= 0; i-- {
		sb.WriteString(parts[i])
		if i > 0 {
			sb.WriteByte('\\')
		}
	}
	return sb.String()
}

// FullPathLocked reconstructs the full Windows path for Files[idx]. Caller must hold RLock.
func (v *VolumeIndex) FullPathLocked(idx int) string {
	e := &v.Files[idx]
	dir := v.DirPathLocked(e.ParentID)
	name := v.NameStringLocked(idx)
	if strings.HasSuffix(dir, `\`) {
		return dir + name
	}
	return dir + `\` + name
}

// AddEntryLocked appends a file or directory record into v and updates active counts. Caller must hold v.mu.Lock().
func (v *VolumeIndex) AddEntryLocked(name string, parentID int32, size int64, modNano int64, isDir bool, frn uint64) int {
	off, n, ascii := v.AppendNameLocked(name)
	var flags uint8
	var extID uint16
	if isDir {
		flags |= FlagIsDir
		v.ActiveDirs++
	} else {
		ext := strings.ToLower(filepath.Ext(name))
		extID = v.InternExtLocked(ext)
		v.ActiveFiles++
	}
	if ascii {
		flags |= FlagASCII
	}

	var modSec uint32
	if modNano > 0 {
		sec := modNano / int64(time.Second)
		if sec > 0 {
			modSec = uint32(sec)
		}
	}
	volByte := byte(0)
	if len(v.Drive) > 0 {
		volByte = v.Drive[0]
	}

	idx := len(v.Files)
	v.Files = append(v.Files, FileRec{
		NameOff:  off,
		NameLen:  n,
		ExtID:    extID,
		ParentID: parentID,
		ModSec:   modSec,
		Size:     size,
		Flags:    flags,
		Volume:   volByte,
	})
	if frn != 0 {
		for len(v.FRNs) < idx {
			v.FRNs = append(v.FRNs, 0)
		}
		v.FRNs = append(v.FRNs, frn)
		if v.FRNToFile == nil {
			v.FRNToFile = make(map[uint64]int32)
		}
		v.FRNToFile[frn] = int32(idx)
	}
	if v.dirEntryCache != nil {
		if m, ok := v.dirEntryCache[parentID]; ok {
			m[dirCacheKey(name, isDir)] = idx
		}
	}
	return idx
}

// MarkDeletedLocked marks Files[idx] as deleted and updates active counts. Caller must hold v.mu.Lock().
func (v *VolumeIndex) MarkDeletedLocked(idx int) {
	if idx < 0 || idx >= len(v.Files) {
		return
	}
	e := &v.Files[idx]
	if e.Flags&FlagDeleted != 0 {
		return
	}
	e.Flags |= FlagDeleted
	if v.dirEntryCache != nil {
		if m, ok := v.dirEntryCache[e.ParentID]; ok {
			key := dirCacheKey(v.NameStringLocked(idx), e.Flags&FlagIsDir != 0)
			if cur, exists := m[key]; exists && cur == idx {
				delete(m, key)
			}
		}
	}
	if e.Flags&FlagIsDir != 0 {
		if v.ActiveDirs > 0 {
			v.ActiveDirs--
		}
	} else {
		if v.ActiveFiles > 0 {
			v.ActiveFiles--
		}
	}
}

// Counts returns O(1) active file and directory counts.
func (v *VolumeIndex) Counts() (files int, dirs int) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.ActiveFiles, v.ActiveDirs
}

// SnapshotSwap replaces v's arena atomically while preserving Drive & RootPrefix.
func (v *VolumeIndex) SnapshotSwap(
	nameBlob []byte,
	extTable []string,
	extMap map[string]uint16,
	dirs []DirNode,
	files []FileRec,
	frns []uint64,
	dirByPath map[string]int32,
	frnToDir map[uint64]int32,
	frnToFile map[uint64]int32,
	activeFiles int,
	activeDirs int,
	journalID uint64,
	lastUSN int64,
	source string,
) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.NameBlob = nameBlob
	if len(extTable) == 0 {
		extTable = []string{""}
	}
	v.ExtTable = extTable
	if extMap == nil {
		extMap = map[string]uint16{"": 0}
	}
	v.ExtMap = extMap
	v.Dirs = dirs
	v.Files = files
	v.FRNs = frns
	if dirByPath == nil {
		dirByPath = make(map[string]int32)
	}
	v.DirByPath = dirByPath
	if frnToDir == nil {
		frnToDir = make(map[uint64]int32)
	}
	v.FRNToDir = frnToDir
	if frnToFile == nil {
		frnToFile = make(map[uint64]int32)
	}
	v.FRNToFile = frnToFile
	v.ActiveFiles = activeFiles
	v.ActiveDirs = activeDirs
	v.USNJournalID = journalID
	v.LastUSN = lastUSN
	v.Source = source
	v.dirEntryCache = nil
	v.Generation++
}

// RLock / RUnlock / Lock / Unlock expose locking for search and watchers.
func (v *VolumeIndex) RLock()   { v.mu.RLock() }
func (v *VolumeIndex) RUnlock() { v.mu.RUnlock() }
func (v *VolumeIndex) Lock()    { v.mu.Lock() }
func (v *VolumeIndex) Unlock()  { v.mu.Unlock() }

// IndexStats describes the global engine status exposed to the UI and SSE stream.
type IndexStats struct {
	TotalFiles       int      `json:"totalFiles"`
	TotalDirs        int      `json:"totalDirs"`
	State            string   `json:"state"`   // "loading", "indexing", "ready"
	Backend          string   `json:"backend"` // "walker", "ntfs", "ntfs-service", "cache"
	IndexingDrive    string   `json:"indexingDrive"`
	LastScanMs       int64    `json:"lastScanMs"`
	Watching         bool     `json:"watching"`
	Drives           []string `json:"drives"`
	ServiceInstalled bool     `json:"serviceInstalled"`
	ServiceRunning   bool     `json:"serviceRunning"`
	Elevated         bool     `json:"elevated"`
	LastError        string   `json:"lastError,omitempty"`
}

// ItemMeta represents lightweight resolved metadata for a file or directory.
type ItemMeta struct {
	Path      string `json:"path"`
	Name      string `json:"name"`
	ParentDir string `json:"parentDir"`
	Ext       string `json:"ext"`
	Size      int64  `json:"size"`
	ModTime   int64  `json:"modTime"`
	IsDir     bool   `json:"isDir"`
	Drive     string `json:"drive"`
}
