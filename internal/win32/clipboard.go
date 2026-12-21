package win32

import (
	"encoding/binary"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cfUnicodeText = 13
	cfHDrop       = 15
	gmemMoveable  = 0x0002
)

var (
	modUser32  = windows.NewLazySystemDLL("user32.dll")
	modShell32 = windows.NewLazySystemDLL("shell32.dll")
	modKernel  = windows.NewLazySystemDLL("kernel32.dll")

	procOpenClipboard             = modUser32.NewProc("OpenClipboard")
	procCloseClipboard            = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard            = modUser32.NewProc("EmptyClipboard")
	procGetClipboardData          = modUser32.NewProc("GetClipboardData")
	procSetClipboardData          = modUser32.NewProc("SetClipboardData")
	procIsClipboardFormatAvail    = modUser32.NewProc("IsClipboardFormatAvailable")
	procGetClipboardSequenceNumber = modUser32.NewProc("GetClipboardSequenceNumber")
	procDragQueryFileW            = modShell32.NewProc("DragQueryFileW")
	procGlobalAlloc               = modKernel.NewProc("GlobalAlloc")
	procGlobalLock                = modKernel.NewProc("GlobalLock")
	procGlobalUnlock              = modKernel.NewProc("GlobalUnlock")
	procGlobalFree                = modKernel.NewProc("GlobalFree")

	lastOwnClipboardSeq atomic.Uint32
)

// GetClipboardSequenceNumber returns Windows' monotonically increasing clipboard sequence number.
func GetClipboardSequenceNumber() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}

// ClipboardPayload represents the classified contents of the Windows clipboard.
type ClipboardPayload struct {
	Kind     string   `json:"kind"` // "files", "path_text", "text", "empty"
	Paths    []string `json:"paths,omitempty"`
	Text     string   `json:"text,omitempty"`
	Seq      uint32   `json:"seq"`
	FromSelf bool     `json:"fromSelf,omitempty"`
}

func openClipboardWithRetry() error {
	for i := 0; i < 6; i++ {
		r, _, err := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		if i == 5 {
			if err != nil {
				return err
			}
			return errors.New("OpenClipboard failed")
		}
		time.Sleep(15 * time.Millisecond)
	}
	return errors.New("OpenClipboard failed")
}

// ReadClipboard inspects the Windows clipboard for CF_HDROP files or CF_UNICODETEXT paths/text.
func ReadClipboard() (ClipboardPayload, error) {
	seq := GetClipboardSequenceNumber()
	fromSelf := seq != 0 && seq == lastOwnClipboardSeq.Load()

	if err := openClipboardWithRetry(); err != nil {
		return ClipboardPayload{Kind: "empty", Seq: seq, FromSelf: fromSelf}, err
	}
	defer procCloseClipboard.Call()

	// 1. Check CF_HDROP (copied files from Explorer, Everything, WeChat, desktop, etc.).
	if avail, _, _ := procIsClipboardFormatAvail.Call(cfHDrop); avail != 0 {
		hDrop, _, _ := procGetClipboardData.Call(cfHDrop)
		if hDrop != 0 {
			countRet, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
			count := int(countRet)
			if count > 0 && count < 10000 {
				paths := make([]string, 0, count)
				for i := 0; i < count; i++ {
					charLen, _, _ := procDragQueryFileW.Call(hDrop, uintptr(i), 0, 0)
					if charLen == 0 || charLen > 32768 {
						continue
					}
					buf := make([]uint16, charLen+1)
					procDragQueryFileW.Call(hDrop, uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
					p := windows.UTF16ToString(buf)
					if p != "" {
						paths = append(paths, filepath.Clean(p))
					}
				}
				if len(paths) > 0 {
					return ClipboardPayload{
						Kind:     "files",
						Paths:    paths,
						Seq:      seq,
						FromSelf: fromSelf,
					}, nil
				}
			}
		}
	}

	// 2. Check CF_UNICODETEXT.
	if avail, _, _ := procIsClipboardFormatAvail.Call(cfUnicodeText); avail != 0 {
		hMem, _, _ := procGetClipboardData.Call(cfUnicodeText)
		if hMem != 0 {
			ptr, _, _ := procGlobalLock.Call(hMem)
			if ptr != 0 {
				text := windows.UTF16PtrToString((*uint16)(unsafe.Pointer(ptr)))
				procGlobalUnlock.Call(hMem)

				if paths := ExtractExistingPathsFromText(text); len(paths) > 0 {
					return ClipboardPayload{
						Kind:     "path_text",
						Paths:    paths,
						Text:     text,
						Seq:      seq,
						FromSelf: fromSelf,
					}, nil
				}
				if text != "" {
					return ClipboardPayload{
						Kind:     "text",
						Text:     text,
						Seq:      seq,
						FromSelf: fromSelf,
					}, nil
				}
			}
		}
	}

	return ClipboardPayload{Kind: "empty", Seq: seq, FromSelf: fromSelf}, nil
}

// ExtractExistingPathsFromText parses single or multi-line copied paths (including quoted or file:/// URIs)
// and returns those that exist on disk.
func ExtractExistingPathsFromText(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(trimmed, "\n")
	if len(lines) > 100 {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, line := range lines {
		cand := NormalizeClipboardPathCandidate(line)
		if cand == "" {
			continue
		}
		if _, err := os.Stat(cand); err == nil {
			key := strings.ToLower(cand)
			if !seen[key] {
				seen[key] = true
				out = append(out, cand)
			}
		}
	}
	return out
}

// NormalizeClipboardPathCandidate cleans quotes, file:/// URIs, and slashes from a path candidate.
func NormalizeClipboardPathCandidate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if (strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`)) ||
		(strings.HasPrefix(s, `'`) && strings.HasSuffix(s, `'`)) {
		if len(s) >= 2 {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	if strings.HasPrefix(strings.ToLower(s), "file:///") {
		if u, err := url.Parse(s); err == nil {
			decoded, uErr := url.PathUnescape(u.Path)
			if uErr == nil {
				s = strings.TrimPrefix(decoded, "/")
			}
		}
	}
	s = strings.ReplaceAll(s, "/", `\`)
	// Must look like a Windows drive path or UNC path.
	isDrive := len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && s[2] == '\\'
	isUNC := strings.HasPrefix(s, `\\`) && len(s) >= 5
	if !isDrive && !isUNC {
		return ""
	}
	return filepath.Clean(s)
}

// WriteClipboardText sets CF_UNICODETEXT on the Windows clipboard.
func WriteClipboardText(text string) error {
	if err := openClipboardWithRetry(); err != nil {
		return err
	}
	wrote := false
	defer func() {
		if wrote {
			lastOwnClipboardSeq.Store(GetClipboardSequenceNumber())
		}
	}()
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	u16, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	byteLen := uintptr(len(u16) * 2)
	hMem, _, e1 := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return e1
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("GlobalLock failed")
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16))
	copy(dst, u16)
	procGlobalUnlock.Call(hMem)

	r, _, e2 := procSetClipboardData.Call(cfUnicodeText, hMem)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return e2
	}
	wrote = true
	return nil
}

// WriteClipboardFiles sets CF_HDROP on the Windows clipboard so files can be pasted into Explorer or chat apps.
func WriteClipboardFiles(paths []string) error {
	if len(paths) == 0 {
		return errors.New("no paths provided")
	}
	var utf16Payload []uint16
	for _, p := range paths {
		clean := filepath.Clean(p)
		enc := utf16.Encode([]rune(clean))
		utf16Payload = append(utf16Payload, enc...)
		utf16Payload = append(utf16Payload, 0)
	}
	utf16Payload = append(utf16Payload, 0) // double NUL terminator

	// DROPFILES struct is 20 bytes:
	// DWORD pFiles (20), POINT pt (0,0), BOOL fNC (0), BOOL fWide (1).
	const dropfilesHeaderSize = 20
	totalBytes := dropfilesHeaderSize + len(utf16Payload)*2

	if err := openClipboardWithRetry(); err != nil {
		return err
	}
	wrote := false
	defer func() {
		if wrote {
			lastOwnClipboardSeq.Store(GetClipboardSequenceNumber())
		}
	}()
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	hMem, _, e1 := procGlobalAlloc.Call(gmemMoveable, uintptr(totalBytes))
	if hMem == 0 {
		return e1
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return errors.New("GlobalLock failed")
	}

	buf := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), totalBytes)
	for i := 0; i < dropfilesHeaderSize; i++ {
		buf[i] = 0
	}
	binary.LittleEndian.PutUint32(buf[0:4], dropfilesHeaderSize) // pFiles
	binary.LittleEndian.PutUint32(buf[16:20], 1)                 // fWide = TRUE

	u16Dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr+dropfilesHeaderSize)), len(utf16Payload))
	copy(u16Dst, utf16Payload)
	procGlobalUnlock.Call(hMem)

	r, _, e2 := procSetClipboardData.Call(cfHDrop, hMem)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return e2
	}
	wrote = true
	return nil
}
