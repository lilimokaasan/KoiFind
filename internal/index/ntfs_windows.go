package index

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"koifind/internal/logging"
)

const (
	fsctlEnumUsnData     = 0x000900b3
	fsctlQueryUsnJournal = 0x000900f4
	fsctlReadUsnJournal  = 0x000900bb

	ntfsRootFRN = uint64(0x0005000000000005)
	frnMask     = uint64(0x0000FFFFFFFFFFFF)

	usnReasonFileCreate = 0x00000100
	usnReasonFileDelete = 0x00000200
	usnReasonRenameOld  = 0x00001000
	usnReasonRenameNew  = 0x00002000
	usnReasonClose      = 0x80000000
)

type usnJournalDataV0 struct {
	UsnJournalID    uint64
	FirstUsn        int64
	NextUsn         int64
	LowestValidUsn  int64
	MaxUsn          int64
	MaximumSize     uint64
	AllocationDelta uint64
}

type mftEnumDataV0 struct {
	StartFileReferenceNumber uint64
	LowUsn                   int64
	HighUsn                  int64
}

type readUsnJournalDataV0 struct {
	StartUsn          int64
	ReasonMask        uint32
	ReturnOnlyOnClose uint32
	Timeout           uint64
	BytesToWaitFor    uint64
	UsnJournalID      uint64
}

type ntfsRecord struct {
	FRN       uint64
	ParentFRN uint64
	Name      string
	Attrs     uint32
	Reason    uint32
}

// CanAccessNTFS tests whether the current process has volume read privileges for drive (e.g. "C:").
func CanAccessNTFS(drive string) bool {
	h, err := openVolumeHandle(drive)
	if err != nil {
		return false
	}
	_ = windows.CloseHandle(h)
	return true
}

func openVolumeHandle(drive string) (windows.Handle, error) {
	clean := strings.TrimRight(strings.TrimSpace(drive), `\`)
	volPath := `\\.\` + strings.ToUpper(clean)
	ptr, err := windows.UTF16PtrFromString(volPath)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(
		ptr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

func queryUSNJournal(h windows.Handle) (usnJournalDataV0, error) {
	var jd usnJournalDataV0
	var returned uint32
	err := windows.DeviceIoControl(
		h,
		fsctlQueryUsnJournal,
		nil,
		0,
		(*byte)(unsafe.Pointer(&jd)),
		uint32(unsafe.Sizeof(jd)),
		&returned,
		nil,
	)
	return jd, err
}

func parseUSNRecords(buf []byte) ([]ntfsRecord, int64) {
	if len(buf) < 8 {
		return nil, 0
	}
	nextVal := int64(binary.LittleEndian.Uint64(buf[:8]))
	var recs []ntfsRecord
	offset := 8
	for offset+60 <= len(buf) {
		recLen := int(binary.LittleEndian.Uint32(buf[offset : offset+4]))
		if recLen < 60 || offset+recLen > len(buf) {
			break
		}
		majorVer := binary.LittleEndian.Uint16(buf[offset+4 : offset+6])
		if majorVer == 2 {
			frn := binary.LittleEndian.Uint64(buf[offset+8 : offset+16]) & frnMask
			parentFRN := binary.LittleEndian.Uint64(buf[offset+16 : offset+24]) & frnMask
			reason := binary.LittleEndian.Uint32(buf[offset+40 : offset+44])
			attrs := binary.LittleEndian.Uint32(buf[offset+52 : offset+56])
			nameLen := int(binary.LittleEndian.Uint16(buf[offset+56 : offset+58]))
			nameOff := int(binary.LittleEndian.Uint16(buf[offset+58 : offset+60]))
			if nameLen > 0 && nameOff >= 60 && offset+nameOff+nameLen <= offset+recLen {
				u16 := make([]uint16, nameLen/2)
				for i := range u16 {
					u16[i] = binary.LittleEndian.Uint16(buf[offset+nameOff+i*2 : offset+nameOff+i*2+2])
				}
				name := string(utf16.Decode(u16))
				if name != "" && name != "." && name != ".." {
					recs = append(recs, ntfsRecord{
						FRN:       frn,
						ParentFRN: parentFRN,
						Name:      name,
						Attrs:     attrs,
						Reason:    reason,
					})
				}
			}
		}
		offset += recLen
	}
	return recs, nextVal
}

// EnumerateNTFS reads the MFT via FSCTL_ENUM_USN_DATA into vol's pointer-free arena.
func EnumerateNTFS(ctx context.Context, vol *VolumeIndex, opts WalkOptions) error {
	h, err := openVolumeHandle(vol.Drive)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)

	jd, err := queryUSNJournal(h)
	if err != nil {
		return fmt.Errorf("query usn journal %s: %w", vol.Drive, err)
	}

	med := mftEnumDataV0{
		StartFileReferenceNumber: 0,
		LowUsn:                   0,
		HighUsn:                  jd.NextUsn,
	}

	buf := make([]byte, 64*1024)
	type rawNode struct {
		frn       uint64
		parentFRN uint64
		name      string
		lower     string
		attrs     uint32
		isDir     bool
	}
	rawDirs := make(map[uint64]*rawNode, 32768)
	rawFiles := make([]rawNode, 0, 131072)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var bytesRet uint32
		err := windows.DeviceIoControl(
			h,
			fsctlEnumUsnData,
			(*byte)(unsafe.Pointer(&med)),
			uint32(unsafe.Sizeof(med)),
			&buf[0],
			uint32(len(buf)),
			&bytesRet,
			nil,
		)
		if err != nil {
			if errors.Is(err, windows.ERROR_HANDLE_EOF) {
				break
			}
			return err
		}
		if bytesRet <= 8 {
			break
		}
		recs, nextFRN := parseUSNRecords(buf[:bytesRet])
		med.StartFileReferenceNumber = uint64(nextFRN)
		for _, r := range recs {
			isHidden := r.Attrs&windows.FILE_ATTRIBUTE_HIDDEN != 0
			isSystem := r.Attrs&windows.FILE_ATTRIBUTE_SYSTEM != 0
			if (!opts.IncludeHidden && isHidden) || (!opts.IncludeSystem && isSystem) {
				continue
			}
			isDir := r.Attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
			node := rawNode{
				frn:       r.FRN,
				parentFRN: r.ParentFRN,
				name:      r.Name,
				lower:     strings.ToLower(r.Name),
				attrs:     r.Attrs,
				isDir:     isDir,
			}
			if isDir {
				rawDirs[r.FRN] = &node
			} else {
				rawFiles = append(rawFiles, node)
			}
		}
	}

	rootFRN := ntfsRootFRN & frnMask
	matcher := newExcludeMatcher(opts.ExcludeDirs)

	nameBlob := make([]byte, 0, 128*1024)
	extTable := []string{""}
	extMap := map[string]uint16{"": 0}
	dirs := []DirNode{{ID: 0, ParentID: -1, FRN: rootFRN}}
	frnToDir := map[uint64]int32{rootFRN: 0}
	dirByPath := map[string]int32{"": 0}
	excludedFRNs := make(map[uint64]bool)

	type dirBuildState int
	const (
		stateUnvisited dirBuildState = iota
		stateVisiting
		stateReady
		stateExcluded
	)
	states := make(map[uint64]dirBuildState, len(rawDirs))
	states[rootFRN] = stateReady
	relCache := make(map[uint64]string, len(rawDirs))
	relCache[rootFRN] = ""

	var resolveDir func(frn uint64, depth int) (int32, bool)
	resolveDir = func(frn uint64, depth int) (int32, bool) {
		if depth > 96 {
			return -1, false
		}
		if frn == rootFRN {
			return 0, true
		}
		switch states[frn] {
		case stateReady:
			return frnToDir[frn], true
		case stateExcluded, stateVisiting:
			return -1, false
		}
		rn, ok := rawDirs[frn]
		if !ok {
			states[frn] = stateExcluded
			return -1, false
		}
		states[frn] = stateVisiting
		parentID, ok := resolveDir(rn.parentFRN, depth+1)
		if !ok {
			states[frn] = stateExcluded
			excludedFRNs[frn] = true
			return -1, false
		}
		parentRel := relCache[rn.parentFRN]
		relLower := rn.lower
		if parentRel != "" {
			relLower = parentRel + `\` + rn.lower
		}
		if matcher.matches(rn.lower, relLower) {
			states[frn] = stateExcluded
			excludedFRNs[frn] = true
			return -1, false
		}
		off, n, _ := appendNameToBlob(&nameBlob, rn.name)
		id := int32(len(dirs))
		dirs = append(dirs, DirNode{
			ID:       id,
			ParentID: parentID,
			NameOff:  off,
			NameLen:  n,
			FRN:      rn.frn,
		})
		frnToDir[rn.frn] = id
		dirByPath[relLower] = id
		relCache[rn.frn] = relLower
		states[rn.frn] = stateReady
		return id, true
	}

	volByte := byte(0)
	if len(vol.Drive) > 0 {
		volByte = vol.Drive[0]
	}

	files := make([]FileRec, 0, len(rawFiles)+len(rawDirs)/2)
	frns := make([]uint64, 0, len(rawFiles)+len(rawDirs)/2)
	frnToFile := make(map[uint64]int32, len(rawFiles)+len(rawDirs))
	activeFiles := 0
	activeDirs := 0

	for frn, rn := range rawDirs {
		if frn == rootFRN {
			continue
		}
		if _, ok := resolveDir(frn, 0); !ok {
			continue
		}
		parentID := frnToDir[rn.parentFRN]
		off, n, ascii := appendNameToBlob(&nameBlob, rn.name)
		flags := FlagIsDir
		if ascii {
			flags |= FlagASCII
		}
		idx := len(files)
		files = append(files, FileRec{
			NameOff:  off,
			NameLen:  n,
			ParentID: parentID,
			Flags:    flags,
			Volume:   volByte,
		})
		frns = append(frns, rn.frn)
		frnToFile[rn.frn] = int32(idx)
		activeDirs++
	}

	for _, rf := range rawFiles {
		if excludedFRNs[rf.parentFRN] {
			continue
		}
		parentID, ok := resolveDir(rf.parentFRN, 0)
		if !ok {
			continue
		}
		if matcher.matches(rf.lower, "") {
			continue
		}
		off, n, ascii := appendNameToBlob(&nameBlob, rf.name)
		var flags uint8
		if ascii {
			flags |= FlagASCII
		}
		extID := internExtInTable(&extTable, extMap, strings.ToLower(filepath.Ext(rf.name)))
		idx := len(files)
		files = append(files, FileRec{
			NameOff:  off,
			NameLen:  n,
			ExtID:    extID,
			ParentID: parentID,
			Flags:    flags,
			Volume:   volByte,
		})
		frns = append(frns, rf.frn)
		frnToFile[rf.frn] = int32(idx)
		activeFiles++
	}

	vol.SnapshotSwap(nameBlob, extTable, extMap, dirs, files, frns, dirByPath, frnToDir, frnToFile, activeFiles, activeDirs, jd.UsnJournalID, jd.NextUsn, "ntfs")
	if opts.OnProgress != nil {
		opts.OnProgress(vol.Drive, activeFiles, activeDirs)
	}
	return nil
}

// StartUSNTailer polls FSCTL_READ_USN_JOURNAL on vol until ctx is canceled.
func StartUSNTailer(ctx context.Context, vol *VolumeIndex, opts WalkOptions, onDelta func()) error {
	h, err := openVolumeHandle(vol.Drive)
	if err != nil {
		return err
	}
	matcher := newExcludeMatcher(opts.ExcludeDirs)

	logging.SafeGo("usn-tailer-"+vol.Drive, func() {
		defer windows.CloseHandle(h)
		buf := make([]byte, 64*1024)
		ticker := time.NewTicker(1200 * time.Millisecond)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			vol.mu.RLock()
			journalID := vol.USNJournalID
			lastUSN := vol.LastUSN
			vol.mu.RUnlock()
			if journalID == 0 {
				continue
			}

			ru := readUsnJournalDataV0{
				StartUsn:          lastUSN,
				ReasonMask:        usnReasonFileCreate | usnReasonFileDelete | usnReasonRenameOld | usnReasonRenameNew | usnReasonClose,
				ReturnOnlyOnClose: 0,
				UsnJournalID:      journalID,
			}
			var bytesRet uint32
			err := windows.DeviceIoControl(
				h,
				fsctlReadUsnJournal,
				(*byte)(unsafe.Pointer(&ru)),
				uint32(unsafe.Sizeof(ru)),
				&buf[0],
				uint32(len(buf)),
				&bytesRet,
				nil,
			)
			if err != nil || bytesRet <= 8 {
				continue
			}
			recs, nextUSN := parseUSNRecords(buf[:bytesRet])
			if applyUSNDelta(vol, matcher, opts, recs, nextUSN) && onDelta != nil {
				onDelta()
			}
		}
	})
	return nil
}

func applyUSNDelta(vol *VolumeIndex, matcher excludeMatcher, opts WalkOptions, recs []ntfsRecord, nextUSN int64) bool {
	vol.mu.Lock()
	defer vol.mu.Unlock()
	if nextUSN > vol.LastUSN {
		vol.LastUSN = nextUSN
	}
	changed := false

	for _, r := range recs {
		isDelete := r.Reason&usnReasonFileDelete != 0
		isRenameOld := r.Reason&usnReasonRenameOld != 0
		isCreateOrNew := r.Reason&(usnReasonFileCreate|usnReasonRenameNew) != 0

		if isDelete || isRenameOld {
			if idx, ok := vol.FRNToFile[r.FRN]; ok && int(idx) < len(vol.Files) {
				vol.MarkDeletedLocked(int(idx))
				delete(vol.FRNToFile, r.FRN)
				changed = true
			}
			continue
		}
		if !isCreateOrNew {
			continue
		}

		isHidden := r.Attrs&windows.FILE_ATTRIBUTE_HIDDEN != 0
		isSystem := r.Attrs&windows.FILE_ATTRIBUTE_SYSTEM != 0
		if (!opts.IncludeHidden && isHidden) || (!opts.IncludeSystem && isSystem) {
			continue
		}
		lower := strings.ToLower(r.Name)
		if matcher.matches(lower, "") {
			continue
		}
		parentID, ok := vol.FRNToDir[r.ParentFRN]
		if !ok {
			continue
		}
		isDir := r.Attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0
		if isDir {
			if _, exists := vol.FRNToDir[r.FRN]; !exists {
				off, n, _ := vol.AppendNameLocked(r.Name)
				newDirID := int32(len(vol.Dirs))
				vol.Dirs = append(vol.Dirs, DirNode{
					ID:       newDirID,
					ParentID: parentID,
					NameOff:  off,
					NameLen:  n,
					FRN:      r.FRN,
				})
				vol.FRNToDir[r.FRN] = newDirID
			}
		}

		if existingIdx, exists := vol.FRNToFile[r.FRN]; exists && int(existingIdx) < len(vol.Files) {
			vol.MarkDeletedLocked(int(existingIdx))
		}
		vol.AddEntryLocked(r.Name, parentID, 0, 0, isDir, r.FRN)
		changed = true
	}
	return changed
}
