package index

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

var cacheMagic = [8]byte{'K', 'O', 'I', 'F', 'I', 'N', 'D', '2'}

// DefaultCachePath returns %LOCALAPPDATA%\KoiFind\index.bin.
func DefaultCachePath() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		var err error
		base, err = os.UserConfigDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(base, "KoiFind", "index.bin"), nil
}

// SaveCache atomically writes all VolumeIndexes to path using compact KOIFIND2 arena format.
func SaveCache(path string, vols []*VolumeIndex) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmpPath := path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 512*1024)

	if _, err := bw.Write(cacheMagic[:]); err != nil {
		_ = f.Close()
		return err
	}
	if err := binary.Write(bw, binary.LittleEndian, time.Now().Unix()); err != nil {
		_ = f.Close()
		return err
	}
	if err := binary.Write(bw, binary.LittleEndian, uint32(len(vols))); err != nil {
		_ = f.Close()
		return err
	}

	for _, vol := range vols {
		vol.mu.RLock()
		err := writeVolumeBinary(bw, vol)
		vol.mu.RUnlock()
		if err != nil {
			_ = f.Close()
			return err
		}
	}

	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	fromPtr, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func writeVolumeBinary(w *bufio.Writer, vol *VolumeIndex) error {
	if err := writeStr(w, vol.Drive); err != nil {
		return err
	}
	if err := writeStr(w, vol.RootPrefix); err != nil {
		return err
	}
	if err := writeStr(w, vol.Source); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, vol.USNJournalID); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, vol.LastUSN); err != nil {
		return err
	}

	// NameBlob
	if err := binary.Write(w, binary.LittleEndian, uint64(len(vol.NameBlob))); err != nil {
		return err
	}
	if _, err := w.Write(vol.NameBlob); err != nil {
		return err
	}

	// ExtTable
	if err := binary.Write(w, binary.LittleEndian, uint32(len(vol.ExtTable))); err != nil {
		return err
	}
	for _, ext := range vol.ExtTable {
		if err := writeStr(w, ext); err != nil {
			return err
		}
	}

	// Dirs
	if err := binary.Write(w, binary.LittleEndian, uint32(len(vol.Dirs))); err != nil {
		return err
	}
	for i := range vol.Dirs {
		d := &vol.Dirs[i]
		if err := binary.Write(w, binary.LittleEndian, d.ParentID); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, d.NameOff); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, d.NameLen); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, d.FRN); err != nil {
			return err
		}
	}

	// Files (write active records; FRN table optional)
	if err := binary.Write(w, binary.LittleEndian, uint32(len(vol.Files))); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, uint32(vol.ActiveFiles)); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, uint32(vol.ActiveDirs)); err != nil {
		return err
	}
	for i := range vol.Files {
		e := &vol.Files[i]
		if err := binary.Write(w, binary.LittleEndian, e.NameOff); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, e.NameLen); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, e.ExtID); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, e.ParentID); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, e.ModSec); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, e.Size); err != nil {
			return err
		}
		if err := w.WriteByte(e.Flags); err != nil {
			return err
		}
		if err := w.WriteByte(e.Volume); err != nil {
			return err
		}
	}

	if err := binary.Write(w, binary.LittleEndian, uint32(len(vol.FRNs))); err != nil {
		return err
	}
	for _, frn := range vol.FRNs {
		if err := binary.Write(w, binary.LittleEndian, frn); err != nil {
			return err
		}
	}
	return nil
}

// LoadCache loads cached VolumeIndexes from path.
func LoadCache(path string) ([]*VolumeIndex, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	br := bufio.NewReaderSize(f, 512*1024)
	var magic [8]byte
	if _, err := io.ReadFull(br, magic[:]); err != nil {
		return nil, 0, err
	}
	if magic != cacheMagic {
		return nil, 0, errors.New("invalid index cache header")
	}

	var savedAt int64
	if err := binary.Read(br, binary.LittleEndian, &savedAt); err != nil {
		return nil, 0, err
	}
	var volCount uint32
	if err := binary.Read(br, binary.LittleEndian, &volCount); err != nil {
		return nil, 0, err
	}
	if volCount > 64 {
		return nil, 0, errors.New("corrupt volume count in cache")
	}

	vols := make([]*VolumeIndex, 0, volCount)
	for i := uint32(0); i < volCount; i++ {
		vol, err := readVolumeBinary(br)
		if err != nil {
			return nil, 0, err
		}
		vols = append(vols, vol)
	}
	return vols, savedAt, nil
}

func readVolumeBinary(r *bufio.Reader) (*VolumeIndex, error) {
	drive, err := readStr(r)
	if err != nil {
		return nil, err
	}
	rootPrefix, err := readStr(r)
	if err != nil {
		return nil, err
	}
	source, err := readStr(r)
	if err != nil {
		return nil, err
	}
	var journalID uint64
	var lastUSN int64
	if err := binary.Read(r, binary.LittleEndian, &journalID); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &lastUSN); err != nil {
		return nil, err
	}

	var blobLen uint64
	if err := binary.Read(r, binary.LittleEndian, &blobLen); err != nil {
		return nil, err
	}
	if blobLen > 2*1024*1024*1024 {
		return nil, errors.New("corrupt blob size")
	}
	nameBlob := make([]byte, blobLen)
	if _, err := io.ReadFull(r, nameBlob); err != nil {
		return nil, err
	}

	var extCount uint32
	if err := binary.Read(r, binary.LittleEndian, &extCount); err != nil {
		return nil, err
	}
	if extCount > 65536 {
		return nil, errors.New("corrupt ext count")
	}
	extTable := make([]string, extCount)
	extMap := make(map[string]uint16, extCount)
	for i := uint32(0); i < extCount; i++ {
		ext, err := readStr(r)
		if err != nil {
			return nil, err
		}
		extTable[i] = ext
		extMap[ext] = uint16(i)
	}

	var dirCount uint32
	if err := binary.Read(r, binary.LittleEndian, &dirCount); err != nil {
		return nil, err
	}
	if dirCount > 10_000_000 {
		return nil, errors.New("corrupt dir count")
	}
	dirs := make([]DirNode, dirCount)
	frnToDir := make(map[uint64]int32)
	for i := uint32(0); i < dirCount; i++ {
		var parentID int32
		var nameOff uint32
		var nameLen uint16
		var frn uint64
		if err := binary.Read(r, binary.LittleEndian, &parentID); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &nameOff); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &nameLen); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &frn); err != nil {
			return nil, err
		}
		dirs[i] = DirNode{
			ID:       int32(i),
			ParentID: parentID,
			NameOff:  nameOff,
			NameLen:  nameLen,
			FRN:      frn,
		}
		if frn != 0 {
			frnToDir[frn] = int32(i)
		}
	}

	dirByPath := map[string]int32{"": 0}

	var fileCount, activeFiles, activeDirs uint32
	if err := binary.Read(r, binary.LittleEndian, &fileCount); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &activeFiles); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &activeDirs); err != nil {
		return nil, err
	}
	if fileCount > 50_000_000 {
		return nil, errors.New("corrupt file count")
	}

	files := make([]FileRec, fileCount)
	for i := uint32(0); i < fileCount; i++ {
		var rec FileRec
		if err := binary.Read(r, binary.LittleEndian, &rec.NameOff); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &rec.NameLen); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &rec.ExtID); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &rec.ParentID); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &rec.ModSec); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &rec.Size); err != nil {
			return nil, err
		}
		flags, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		volByte, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		rec.Flags = flags
		rec.Volume = volByte
		files[i] = rec
	}

	var frnCount uint32
	if err := binary.Read(r, binary.LittleEndian, &frnCount); err != nil {
		return nil, err
	}
	var frns []uint64
	frnToFile := make(map[uint64]int32)
	if frnCount > 0 && frnCount <= 50_000_000 {
		frns = make([]uint64, frnCount)
		for i := uint32(0); i < frnCount; i++ {
			if err := binary.Read(r, binary.LittleEndian, &frns[i]); err != nil {
				return nil, err
			}
			if frns[i] != 0 && int(i) < len(files) && files[i].Flags&FlagDeleted == 0 {
				frnToFile[frns[i]] = int32(i)
			}
		}
	}

	if source == "" {
		source = "cache"
	}
	return &VolumeIndex{
		Drive:        drive,
		RootPrefix:   rootPrefix,
		NameBlob:     nameBlob,
		ExtTable:     extTable,
		ExtMap:       extMap,
		Dirs:         dirs,
		Files:        files,
		FRNs:         frns,
		DirByPath:    dirByPath,
		FRNToDir:     frnToDir,
		FRNToFile:    frnToFile,
		ActiveFiles:  int(activeFiles),
		ActiveDirs:   int(activeDirs),
		USNJournalID: journalID,
		LastUSN:      lastUSN,
		Source:       source,
	}, nil
}

func writeStr(w *bufio.Writer, s string) error {
	if len(s) > 65535 {
		s = s[:65535]
	}
	if err := binary.Write(w, binary.LittleEndian, uint16(len(s))); err != nil {
		return err
	}
	_, err := w.WriteString(s)
	return err
}

func readStr(r *bufio.Reader) (string, error) {
	var n uint16
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return "", err
	}
	if n == 0 {
		return "", nil
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return string(b), nil
}
