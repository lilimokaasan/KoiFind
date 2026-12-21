package search

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Token represents a single parsed query term.
type Token struct {
	Text      string
	Lower     string
	Negated   bool
	Exact     bool
	IsPath    bool
	IsWild    bool
	WildParts []string
}

// Query holds parsed filters and text tokens.
type Query struct {
	Raw           string
	Category      string // "all", "folders", "images", "docs", "code", "videos", "audio", "archives", "apps"
	OnlyFiles     bool
	OnlyFolders   bool
	Drives        map[string]bool
	Exts          map[string]bool
	PathFilters   []string
	NegPathFilter []string
	MinSize       int64
	MaxSize       int64
	ModAfter      int64
	ModBefore     int64
	Tokens        []Token
}

var categoryExts = map[string]map[string]bool{
	"images": {
		".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".gif": true,
		".bmp": true, ".ico": true, ".svg": true, ".avif": true, ".psd": true, ".raw": true,
	},
	"docs": {
		".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true,
		".ppt": true, ".pptx": true, ".txt": true, ".md": true, ".markdown": true,
		".csv": true, ".rtf": true, ".epub": true,
	},
	"code": {
		".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true,
		".py": true, ".rs": true, ".c": true, ".cpp": true, ".h": true,
		".java": true, ".cs": true, ".html": true, ".css": true, ".scss": true,
		".json": true, ".yaml": true, ".yml": true, ".toml": true, ".sql": true,
		".sh": true, ".ps1": true, ".tmpl": true, ".xml": true,
	},
	"videos": {
		".mp4": true, ".mkv": true, ".mov": true, ".avi": true, ".webm": true,
		".flv": true, ".wmv": true, ".m4v": true,
	},
	"audio": {
		".mp3": true, ".flac": true, ".wav": true, ".aac": true, ".ogg": true,
		".m4a": true, ".opus": true,
	},
	"archives": {
		".zip": true, ".7z": true, ".rar": true, ".tar": true, ".gz": true, ".xz": true,
	},
	"apps": {
		".exe": true, ".msi": true, ".lnk": true, ".bat": true, ".cmd": true, ".appx": true,
	},
}

// ParseQuery parses Everything-style and natural search syntax into a Query.
func ParseQuery(raw, category string, now time.Time) Query {
	q := Query{
		Raw:      strings.TrimSpace(raw),
		Category: strings.ToLower(strings.TrimSpace(category)),
		MinSize:  -1,
		MaxSize:  -1,
	}
	if q.Category == "" {
		q.Category = "all"
	}
	if q.Category == "folders" {
		q.OnlyFolders = true
	}

	parts := splitQueryParts(q.Raw)
	for _, p := range parts {
		if p.text == "" {
			continue
		}
		neg := false
		text := p.text
		if !p.quoted && (strings.HasPrefix(text, "!") || (strings.HasPrefix(text, "-") && len(text) > 1)) {
			neg = true
			text = text[1:]
		}
		lower := strings.ToLower(text)

		if !p.quoted {
			if parseOperator(&q, lower, neg, now) {
				continue
			}
		}

		// Automatic path detection if user types slashes or backslashes.
		isPath := strings.ContainsAny(lower, `\/`)
		if isPath {
			cleanPath := strings.ReplaceAll(lower, "/", `\`)
			if neg {
				q.NegPathFilter = append(q.NegPathFilter, cleanPath)
			} else {
				q.PathFilters = append(q.PathFilters, cleanPath)
			}
			// Also allow basename/segment token matching if not pure directory filter.
			q.Tokens = append(q.Tokens, Token{
				Text:    text,
				Lower:   cleanPath,
				Negated: neg,
				Exact:   p.quoted,
				IsPath:  true,
			})
			continue
		}

		isWild := strings.ContainsAny(lower, "*?")
		var wildParts []string
		if isWild {
			wildParts = strings.Split(lower, "*")
		}
		q.Tokens = append(q.Tokens, Token{
			Text:      text,
			Lower:     lower,
			Negated:   neg,
			Exact:     p.quoted,
			IsWild:    isWild,
			WildParts: wildParts,
		})
	}
	return q
}

// IsEmpty returns true if there is no text query, filter, or non-"all" category.
func (q Query) IsEmpty() bool {
	return q.Raw == "" && (q.Category == "" || q.Category == "all")
}

type rawPart struct {
	text   string
	quoted bool
}

func splitQueryParts(s string) []rawPart {
	var parts []rawPart
	var cur strings.Builder
	inQuote := false
	hasCur := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			if inQuote {
				parts = append(parts, rawPart{text: cur.String(), quoted: true})
				cur.Reset()
				inQuote = false
				hasCur = false
			} else {
				if hasCur && cur.Len() > 0 {
					parts = append(parts, rawPart{text: cur.String(), quoted: false})
					cur.Reset()
				}
				inQuote = true
				hasCur = true
			}
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n') {
			if hasCur && cur.Len() > 0 {
				parts = append(parts, rawPart{text: cur.String(), quoted: false})
				cur.Reset()
			}
			hasCur = false
			continue
		}
		cur.WriteByte(ch)
		hasCur = true
	}
	if hasCur && cur.Len() > 0 {
		parts = append(parts, rawPart{text: cur.String(), quoted: inQuote})
	}
	return parts
}

func parseOperator(q *Query, lower string, neg bool, now time.Time) bool {
	// Drive filter like "c:" or "d:"
	if len(lower) == 2 && lower[1] == ':' && lower[0] >= 'a' && lower[0] <= 'z' {
		if q.Drives == nil {
			q.Drives = make(map[string]bool)
		}
		q.Drives[strings.ToUpper(lower)] = true
		return true
	}

	switch lower {
	case "folder:", "dir:":
		if neg {
			q.OnlyFiles = true
		} else {
			q.OnlyFolders = true
		}
		return true
	case "file:":
		if neg {
			q.OnlyFolders = true
		} else {
			q.OnlyFiles = true
		}
		return true
	}

	if strings.HasPrefix(lower, "ext:") {
		val := strings.TrimPrefix(lower, "ext:")
		if val != "" && !neg {
			if q.Exts == nil {
				q.Exts = make(map[string]bool)
			}
			for _, item := range strings.FieldsFunc(val, func(r rune) bool { return r == ';' || r == ',' }) {
				item = strings.TrimSpace(item)
				if item == "" {
					continue
				}
				if !strings.HasPrefix(item, ".") {
					item = "." + item
				}
				q.Exts[item] = true
			}
		}
		return true
	}

	if strings.HasPrefix(lower, "path:") {
		val := strings.ReplaceAll(strings.TrimPrefix(lower, "path:"), "/", `\`)
		if val != "" {
			if neg {
				q.NegPathFilter = append(q.NegPathFilter, val)
			} else {
				q.PathFilters = append(q.PathFilters, val)
			}
		}
		return true
	}

	if strings.HasPrefix(lower, "size:") {
		val := strings.TrimPrefix(lower, "size:")
		if parseSizeFilter(q, val) {
			return true
		}
	}

	if strings.HasPrefix(lower, "dm:") {
		val := strings.TrimPrefix(lower, "dm:")
		if parseDateFilter(q, val, now) {
			return true
		}
	}

	return false
}

func parseSizeFilter(q *Query, val string) bool {
	if val == "" {
		return false
	}
	op := ">="
	if strings.HasPrefix(val, ">=") || strings.HasPrefix(val, "<=") {
		op = val[:2]
		val = val[2:]
	} else if strings.HasPrefix(val, ">") || strings.HasPrefix(val, "<") {
		op = val[:1]
		val = val[1:]
	} else {
		op = "="
	}
	bytes, ok := parseByteSize(val)
	if !ok {
		return false
	}
	switch op {
	case ">":
		q.MinSize = bytes + 1
	case ">=":
		q.MinSize = bytes
	case "<":
		if bytes > 0 {
			q.MaxSize = bytes - 1
		} else {
			q.MaxSize = 0
		}
	case "<=":
		q.MaxSize = bytes
	case "=":
		q.MinSize = bytes
		q.MaxSize = bytes
	}
	return true
}

func parseByteSize(s string) (int64, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return 0, false
	}
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "gb"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "gb")
	case strings.HasSuffix(s, "g"):
		mult = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "g")
	case strings.HasSuffix(s, "mb"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(s, "mb")
	case strings.HasSuffix(s, "m"):
		mult = 1024 * 1024
		s = strings.TrimSuffix(s, "m")
	case strings.HasSuffix(s, "kb"):
		mult = 1024
		s = strings.TrimSuffix(s, "kb")
	case strings.HasSuffix(s, "k"):
		mult = 1024
		s = strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "b"):
		s = strings.TrimSuffix(s, "b")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n * mult, true
}

func parseDateFilter(q *Query, val string, now time.Time) bool {
	y, m, d := now.Date()
	startOfToday := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	switch val {
	case "today":
		q.ModAfter = startOfToday.UnixNano()
		return true
	case "yesterday":
		q.ModAfter = startOfToday.AddDate(0, 0, -1).UnixNano()
		q.ModBefore = startOfToday.UnixNano()
		return true
	case "week", "thisweek":
		q.ModAfter = startOfToday.AddDate(0, 0, -7).UnixNano()
		return true
	case "month", "thismonth":
		q.ModAfter = startOfToday.AddDate(0, -1, 0).UnixNano()
		return true
	case "year", "thisyear":
		q.ModAfter = startOfToday.AddDate(-1, 0, 0).UnixNano()
		return true
	}
	return false
}

// MatchWildcard matches pattern (supporting * and ?) against target.
func MatchWildcard(pattern, target string) bool {
	matched, err := filepath.Match(pattern, target)
	if err == nil {
		return matched
	}
	return strings.Contains(target, strings.ReplaceAll(pattern, "*", ""))
}
