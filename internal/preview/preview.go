package preview

import (
	"bytes"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	MaxTextBytes  = 8 * 1024
	MaxImageBytes = 15 * 1024 * 1024
)

// ChildItem summarizes an entry inside a previewed folder.
type ChildItem struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
}

// Payload is returned by /api/preview.
type Payload struct {
	Path      string      `json:"path"`
	Name      string      `json:"name"`
	ParentDir string      `json:"parentDir"`
	Ext       string      `json:"ext"`
	Size      int64       `json:"size"`
	ModTime   int64       `json:"modTime"`
	IsDir     bool        `json:"isDir"`
	Kind      string      `json:"kind"` // "image", "text", "folder", "binary"
	Text      string      `json:"text,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
	Children  []ChildItem `json:"children,omitempty"`
	ImageMime string      `json:"imageMime,omitempty"`
}

var imageExts = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
	".bmp":  "image/bmp",
	".ico":  "image/x-icon",
	".svg":  "image/svg+xml",
}

var textExts = map[string]bool{
	".txt": true, ".md": true, ".markdown": true, ".log": true, ".csv": true,
	".json": true, ".yaml": true, ".yml": true, ".toml": true, ".ini": true, ".conf": true,
	".xml": true, ".html": true, ".htm": true, ".css": true, ".scss": true, ".less": true,
	".js": true, ".jsx": true, ".ts": true, ".tsx": true, ".mjs": true, ".cjs": true,
	".go": true, ".py": true, ".rs": true, ".c": true, ".cpp": true, ".h": true, ".hpp": true,
	".java": true, ".cs": true, ".php": true, ".rb": true, ".sql": true, ".sh": true,
	".ps1": true, ".bat": true, ".cmd": true, ".tmpl": true, ".env": true, ".gitignore": true,
}

// Inspect safely reads metadata and a bounded preview for fullPath.
func Inspect(fullPath string) (Payload, error) {
	cleaned := filepath.Clean(fullPath)
	info, err := os.Stat(cleaned)
	if err != nil {
		return Payload{}, err
	}

	name := filepath.Base(cleaned)
	ext := ""
	if !info.IsDir() {
		ext = strings.ToLower(filepath.Ext(name))
	}

	p := Payload{
		Path:      cleaned,
		Name:      name,
		ParentDir: filepath.Dir(cleaned),
		Ext:       ext,
		Size:      info.Size(),
		ModTime:   info.ModTime().UnixNano(),
		IsDir:     info.IsDir(),
		Kind:      "binary",
	}

	if info.IsDir() {
		p.Kind = "folder"
		entries, err := os.ReadDir(cleaned)
		if err == nil {
			limit := 24
			if len(entries) < limit {
				limit = len(entries)
			}
			for i := 0; i < limit; i++ {
				de := entries[i]
				var sz int64
				if !de.IsDir() {
					if fi, iErr := de.Info(); iErr == nil {
						sz = fi.Size()
					}
				}
				p.Children = append(p.Children, ChildItem{
					Name:  de.Name(),
					Path:  filepath.Join(cleaned, de.Name()),
					IsDir: de.IsDir(),
					Size:  sz,
				})
			}
		}
		return p, nil
	}

	if mimeType, ok := imageExts[ext]; ok && info.Size() <= MaxImageBytes {
		p.Kind = "image"
		p.ImageMime = mimeType
		return p, nil
	}

	// Read up to MaxTextBytes + 1 to detect truncation and UTF-8 validity.
	f, err := os.Open(cleaned)
	if err != nil {
		return p, nil
	}
	defer f.Close()

	buf := make([]byte, MaxTextBytes+1)
	n, _ := io.ReadFull(f, buf)
	sample := buf[:n]
	if n > MaxTextBytes {
		p.Truncated = true
		sample = buf[:MaxTextBytes]
	}

	if isLikelyText(ext, sample) {
		p.Kind = "text"
		p.Text = strings.ToValidUTF8(string(sample), "")
	}
	return p, nil
}

// ValidateImageFile validates that fullPath is an allowable local image within MaxImageBytes.
func ValidateImageFile(fullPath string) (string, string, error) {
	cleaned := filepath.Clean(fullPath)
	info, err := os.Stat(cleaned)
	if err != nil {
		return "", "", err
	}
	if info.IsDir() || info.Size() > MaxImageBytes {
		return "", "", os.ErrInvalid
	}
	ext := strings.ToLower(filepath.Ext(cleaned))
	mimeType, ok := imageExts[ext]
	if !ok {
		mimeType = mime.TypeByExtension(ext)
		if !strings.HasPrefix(mimeType, "image/") {
			return "", "", os.ErrInvalid
		}
	}
	return cleaned, mimeType, nil
}

func isLikelyText(ext string, data []byte) bool {
	if len(data) == 0 {
		return textExts[ext]
	}
	probe := data
	if len(probe) > 1024 {
		probe = probe[:1024]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		return false
	}
	if textExts[ext] {
		return true
	}
	// Accept valid UTF-8 text without control binary bytes.
	return utf8.Valid(probe)
}
