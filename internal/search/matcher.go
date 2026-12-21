package search

import (
	"bytes"
	"container/heap"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"koifind/internal/index"
)

// Span marks a [start, end) UTF-16 code unit range in Name or ParentDir.
type Span [2]int

// Result represents a single ranked search hit returned to the frontend.
type Result struct {
	Path        string  `json:"path"`
	Name        string  `json:"name"`
	ParentDir   string  `json:"parentDir"`
	Ext         string  `json:"ext"`
	Size        int64   `json:"size"`
	ModTime     int64   `json:"modTime"`
	IsDir       bool    `json:"isDir"`
	Drive       string  `json:"drive"`
	Score       float64 `json:"score"`
	NameSpans   []Span  `json:"nameSpans,omitempty"`
	ParentSpans []Span  `json:"parentSpans,omitempty"`
}

// Response encapsulates search output and timing metadata.
type Response struct {
	Query        string   `json:"query"`
	Category     string   `json:"category"`
	TotalMatched int      `json:"totalMatched"`
	ElapsedMs    float64  `json:"elapsedMs"`
	Results      []Result `json:"results"`
	Recent       []Result `json:"recent,omitempty"`
}

type candidate struct {
	vol       *index.VolumeIndex
	idx       int
	name      string
	parentDir string
	fullPath  string
	ext       string
	size      int64
	modTime   int64
	isDir     bool
	drive     string
	score     float64
	nameSpans []Span
	pathSpans []Span
}

type minHeap []candidate

func (h minHeap) Len() int           { return len(h) }
func (h minHeap) Less(i, j int) bool { return h[i].score < h[j].score }
func (h minHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *minHeap) Push(x any)        { *h = append(*h, x.(candidate)) }
func (h *minHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

// Search executes a concurrent top-K ranked search across all volumes.
func Search(eng *index.Engine, hist *History, rawQuery, category string, limit int) Response {
	start := time.Now()
	if limit <= 0 {
		limit = 80
	}
	if limit > 200 {
		limit = 200
	}

	q := ParseQuery(rawQuery, category, start)
	if q.IsEmpty() {
		recent := recentResults(hist, 12)
		return Response{
			Query:        rawQuery,
			Category:     q.Category,
			TotalMatched: len(recent),
			ElapsedMs:    float64(time.Since(start).Microseconds()) / 1000.0,
			Results:      nil,
			Recent:       recent,
		}
	}

	vols := eng.Volumes()
	nowUnix := start.Unix()

	type shardOut struct {
		matched int
		items   []candidate
	}

	outs := make([]shardOut, len(vols))
	var wg sync.WaitGroup
	for vi, vol := range vols {
		if len(q.Drives) > 0 && !q.Drives[strings.ToUpper(vol.Drive)] {
			continue
		}
		wg.Add(1)
		go func(i int, v *index.VolumeIndex) {
			defer wg.Done()
			outs[i].matched, outs[i].items = searchVolume(v, q, limit, nowUnix)
		}(vi, vol)
	}
	wg.Wait()

	totalMatched := 0
	h := make(minHeap, 0, limit+1)
	heap.Init(&h)

	for _, out := range outs {
		totalMatched += out.matched
		for _, c := range out.items {
			if hist != nil {
				c.score += hist.Bonus(c.fullPath, nowUnix)
			}
			if h.Len() < limit {
				heap.Push(&h, c)
			} else if c.score > h[0].score {
				h[0] = c
				heap.Fix(&h, 0)
			}
		}
	}

	ranked := make([]candidate, h.Len())
	for i := len(ranked) - 1; i >= 0; i-- {
		ranked[i] = heap.Pop(&h).(candidate)
	}

	results := make([]Result, len(ranked))
	for i, c := range ranked {
		size := c.size
		mod := c.modTime
		if size == 0 && mod == 0 {
			size, mod = index.StatAndCacheMeta(c.vol, c.idx, c.fullPath)
		}
		results[i] = Result{
			Path:        c.fullPath,
			Name:        c.name,
			ParentDir:   c.parentDir,
			Ext:         c.ext,
			Size:        size,
			ModTime:     mod,
			IsDir:       c.isDir,
			Drive:       c.drive,
			Score:       c.score,
			NameSpans:   c.nameSpans,
			ParentSpans: c.pathSpans,
		}
	}

	return Response{
		Query:        rawQuery,
		Category:     q.Category,
		TotalMatched: totalMatched,
		ElapsedMs:    float64(time.Since(start).Microseconds()) / 1000.0,
		Results:      results,
	}
}

func recentResults(hist *History, limit int) []Result {
	if hist == nil {
		return nil
	}
	entries := hist.Recent(limit)
	out := make([]Result, 0, len(entries))
	for _, e := range entries {
		drive := strings.ToUpper(filepath.VolumeName(e.Path))
		out = append(out, Result{
			Path:      e.Path,
			Name:      e.Name,
			ParentDir: e.ParentDir,
			Ext:       e.Ext,
			IsDir:     e.IsDir,
			Drive:     drive,
		})
	}
	return out
}

func searchVolume(vol *index.VolumeIndex, q Query, limit int, nowUnix int64) (int, []candidate) {
	vol.RLock()
	defer vol.RUnlock()

	catSet := categoryExts[q.Category]
	needParentCheck := len(q.PathFilters) > 0 || len(q.NegPathFilter) > 0 || q.OnlyPathMatches()
	dirPaths := make([]string, len(vol.Dirs))
	dirLowers := make([]string, len(vol.Dirs))
	dirReady := make([]bool, len(vol.Dirs))

	getDirPair := func(dirID int32) (string, string) {
		if dirID >= 0 && int(dirID) < len(dirReady) {
			if dirReady[dirID] {
				return dirPaths[dirID], dirLowers[dirID]
			}
			p := vol.DirPathLocked(dirID)
			lp := strings.ToLower(p)
			dirPaths[dirID] = p
			dirLowers[dirID] = lp
			dirReady[dirID] = true
			return p, lp
		}
		p := vol.DirPathLocked(dirID)
		return p, strings.ToLower(p)
	}

	h := make(minHeap, 0, limit+1)
	heap.Init(&h)
	matched := 0
	multiOrPath := len(q.Tokens) >= 2 || hasPathToken(q.Tokens) || hasNegToken(q.Tokens)

	// Precompute whether query tokens are all ASCII for fast-path rejection.
	tokensASCII := true
	for _, t := range q.Tokens {
		if !index.IsASCIIString(t.Lower) {
			tokensASCII = false
			break
		}
	}

	modAfterSec := uint32(0)
	if q.ModAfter > 0 {
		if s := q.ModAfter / int64(time.Second); s > 0 {
			modAfterSec = uint32(s)
		}
	}
	modBeforeSec := uint32(0)
	if q.ModBefore > 0 {
		if s := q.ModBefore / int64(time.Second); s > 0 {
			modBeforeSec = uint32(s)
		}
	}

	for i := range vol.Files {
		e := &vol.Files[i]
		if e.Flags&index.FlagDeleted != 0 {
			continue
		}
		isDir := e.Flags&index.FlagIsDir != 0
		if q.OnlyFolders && !isDir {
			continue
		}
		if q.OnlyFiles && isDir {
			continue
		}

		ext := ""
		if !isDir && e.ExtID > 0 && int(e.ExtID) < len(vol.ExtTable) {
			ext = vol.ExtTable[e.ExtID]
		}
		if catSet != nil && (isDir || !catSet[ext]) {
			continue
		}
		if len(q.Exts) > 0 && (isDir || !q.Exts[ext]) {
			continue
		}
		if q.MinSize >= 0 && e.Size < q.MinSize {
			continue
		}
		if q.MaxSize >= 0 && e.Size > q.MaxSize {
			continue
		}
		if modAfterSec > 0 && e.ModSec > 0 && e.ModSec < modAfterSec {
			continue
		}
		if modBeforeSec > 0 && e.ModSec > 0 && e.ModSec > modBeforeSec {
			continue
		}

		nameBytes := vol.NameBytesLocked(i)
		isASCIIEntry := e.Flags&index.FlagASCII != 0

		var (
			score     float64
			nameStr   string
			nameLower string
			ok        bool
		)

		if isASCIIEntry && tokensASCII {
			ok, score = scoreASCIITokens(nameBytes, q.Tokens)
		} else {
			nameStr = string(nameBytes)
			nameLower = strings.ToLower(nameStr)
			ok, score, _ = matchTokensOnName(nameStr, nameLower, q.Tokens)
		}

		if !ok && !multiOrPath {
			continue
		}
		if !ok && isASCIIEntry && tokensASCII && !hasPathToken(q.Tokens) && !anyASCIITokenMatchesName(nameBytes, q.Tokens) {
			continue
		}

		needFullPath := needParentCheck || !ok
		parentDir, parentLower := getDirPair(e.ParentID)
		var fullLower string
		var fullPath string
		var extraParentSpans []Span

		if needFullPath {
			if nameStr == "" {
				nameStr = string(nameBytes)
			}
			if nameLower == "" {
				nameLower = strings.ToLower(nameStr)
			}
			if strings.HasSuffix(parentDir, `\`) {
				fullPath = parentDir + nameStr
				fullLower = parentLower + nameLower
			} else {
				fullPath = parentDir + `\` + nameStr
				fullLower = parentLower + `\` + nameLower
			}

			if len(q.NegPathFilter) > 0 {
				excluded := false
				for _, nf := range q.NegPathFilter {
					if strings.Contains(fullLower, nf) {
						excluded = true
						break
					}
				}
				if excluded {
					continue
				}
			}

			if len(q.PathFilters) > 0 {
				allOk := true
				for _, pf := range q.PathFilters {
					if !strings.Contains(fullLower, pf) {
						allOk = false
						break
					}
				}
				if !allOk {
					continue
				}
			}

			if !ok {
				ok2, s2, pSpans := matchSplitPathAndName(nameStr, nameLower, parentDir, parentLower, fullLower, q.Tokens)
				if !ok2 {
					continue
				}
				score = s2
				extraParentSpans = pSpans
			}
		}

		if isDir {
			score += 8
		}
		if e.NameLen > 0 {
			score -= float64(minInt(int(e.NameLen), 80)) * 0.15
		}
		if e.ModSec > 0 {
			ageDays := float64(nowUnix-int64(e.ModSec)) / 86400.0
			if ageDays >= 0 && ageDays < 30 {
				score += (30 - ageDays) * 0.6
			}
		}

		matched++
		if h.Len() >= limit && score <= h[0].score {
			continue
		}

		if nameStr == "" {
			nameStr = string(nameBytes)
		}
		if nameLower == "" {
			nameLower = strings.ToLower(nameStr)
		}
		if fullPath == "" {
			if strings.HasSuffix(parentDir, `\`) {
				fullPath = parentDir + nameStr
			} else {
				fullPath = parentDir + `\` + nameStr
			}
		}

		nameSpans := collectNameSpans(nameStr, nameLower, q.Tokens)
		parentSpans := extraParentSpans
		if len(q.PathFilters) > 0 {
			parentSpans = append(parentSpans, collectSubstringSpansUTF16(parentDir, parentLower, q.PathFilters)...)
			parentSpans = mergeSpans(parentSpans)
		}

		cand := candidate{
			vol:       vol,
			idx:       i,
			name:      nameStr,
			parentDir: parentDir,
			fullPath:  fullPath,
			ext:       ext,
			size:      e.Size,
			modTime:   int64(e.ModSec) * int64(time.Second),
			isDir:     isDir,
			drive:     vol.Drive,
			score:     score,
			nameSpans: nameSpans,
			pathSpans: parentSpans,
		}
		if h.Len() < limit {
			heap.Push(&h, cand)
		} else {
			h[0] = cand
			heap.Fix(&h, 0)
		}
	}

	out := make([]candidate, h.Len())
	copy(out, h)
	return matched, out
}

func collectNameSpans(nameStr, nameLower string, tokens []Token) []Span {
	var all []Span
	for _, t := range tokens {
		if t.Negated || t.IsPath {
			continue
		}
		if ok, _, sp := matchTokensOnName(nameStr, nameLower, []Token{t}); ok && len(sp) > 0 {
			all = append(all, sp...)
		}
	}
	return mergeSpans(all)
}

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func equalsFoldASCII(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i := 0; i < len(b); i++ {
		if toLowerASCII(b[i]) != lower[i] {
			return false
		}
	}
	return true
}

func indexFoldASCII(b []byte, lower string) int {
	n := len(lower)
	if n == 0 {
		return 0
	}
	if n > len(b) {
		return -1
	}
	first := lower[0]
	limit := len(b) - n
	for i := 0; i <= limit; i++ {
		if toLowerASCII(b[i]) != first {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			if toLowerASCII(b[i+j]) != lower[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func fuzzyMatchASCII(b []byte, lower string) bool {
	if len(lower) == 0 {
		return true
	}
	ni := 0
	for i := 0; i < len(b); i++ {
		if toLowerASCII(b[i]) == lower[ni] {
			ni++
			if ni == len(lower) {
				return true
			}
		}
	}
	return false
}

func anyASCIITokenMatchesName(nameBytes []byte, tokens []Token) bool {
	hasPositive := false
	for _, t := range tokens {
		if t.Negated || t.IsPath {
			continue
		}
		hasPositive = true
		if t.IsWild {
			if MatchWildcard(t.Lower, strings.ToLower(string(nameBytes))) {
				return true
			}
			continue
		}
		if t.Exact {
			if indexFoldASCII(nameBytes, t.Lower) >= 0 {
				return true
			}
			continue
		}
		if indexFoldASCII(nameBytes, t.Lower) >= 0 {
			return true
		}
		if len(t.Lower) >= 2 && fuzzyMatchASCII(nameBytes, t.Lower) {
			return true
		}
	}
	return !hasPositive
}

func scoreASCIITokens(nameBytes []byte, tokens []Token) (bool, float64) {
	if len(tokens) == 0 {
		return true, 500
	}
	totalScore := 0.0
	stemBytes := nameBytes
	if dot := bytes.LastIndexByte(nameBytes, '.'); dot > 0 {
		stemBytes = nameBytes[:dot]
	}

	for _, t := range tokens {
		if t.IsPath {
			return false, 0
		}
		if t.Negated {
			if t.IsWild {
				// Fallback to wildcard matcher only when wildcards appear.
				if MatchWildcard(t.Lower, strings.ToLower(string(nameBytes))) {
					return false, 0
				}
			} else if indexFoldASCII(nameBytes, t.Lower) >= 0 {
				return false, 0
			}
			continue
		}
		if t.IsWild {
			if !MatchWildcard(t.Lower, strings.ToLower(string(nameBytes))) {
				return false, 0
			}
			totalScore += 620
			continue
		}
		if t.Exact {
			idx := indexFoldASCII(nameBytes, t.Lower)
			if idx < 0 {
				return false, 0
			}
			totalScore += 720
			if equalsFoldASCII(nameBytes, t.Lower) {
				totalScore += 280
			}
			continue
		}
		if equalsFoldASCII(nameBytes, t.Lower) {
			totalScore += 1000
			continue
		}
		if equalsFoldASCII(stemBytes, t.Lower) {
			totalScore += 900
			continue
		}
		if idx := indexFoldASCII(nameBytes, t.Lower); idx >= 0 {
			if idx == 0 {
				totalScore += 760
			} else {
				prev := nameBytes[idx-1]
				cur := nameBytes[idx]
				if prev == '_' || prev == '-' || prev == '.' || prev == ' ' || prev == '(' || prev == '[' ||
					(prev >= 'a' && prev <= 'z' && cur >= 'A' && cur <= 'Z') {
					totalScore += 640
				} else {
					totalScore += 520 - float64(minInt(idx, 40))*0.8
				}
			}
			continue
		}
		if len(t.Lower) >= 2 && fuzzyMatchASCII(nameBytes, t.Lower) {
			totalScore += 320
			continue
		}
		return false, 0
	}
	return true, totalScore
}

func (q Query) OnlyPathMatches() bool {
	for _, t := range q.Tokens {
		if t.IsPath {
			return true
		}
	}
	return false
}

func hasPathToken(tokens []Token) bool {
	for _, t := range tokens {
		if t.IsPath {
			return true
		}
	}
	return false
}

func hasNegToken(tokens []Token) bool {
	for _, t := range tokens {
		if t.Negated {
			return true
		}
	}
	return false
}

func matchSplitPathAndName(name, nameLower, parentDir, parentLower, fullLower string, tokens []Token) (bool, float64, []Span) {
	score := 0.0
	var parentSpans []Span
	hasNameHit := false
	hasPathTok := false

	for _, t := range tokens {
		if t.Negated {
			if t.IsWild {
				if MatchWildcard(t.Lower, nameLower) {
					return false, 0, nil
				}
			} else if strings.Contains(fullLower, t.Lower) {
				return false, 0, nil
			}
			continue
		}
		if t.IsPath {
			hasPathTok = true
			if !strings.Contains(fullLower, t.Lower) {
				return false, 0, nil
			}
			score += 450
			continue
		}

		nOk, nScore, _ := matchTokensOnName(name, nameLower, []Token{t})
		if nOk {
			hasNameHit = true
			score += nScore
			continue
		}

		if t.IsWild {
			return false, 0, nil
		}
		if idx := strings.Index(parentLower, t.Lower); idx >= 0 {
			score += 260
			parentSpans = append(parentSpans, byteSpanToUTF16(parentDir, idx, idx+len(t.Lower)))
			continue
		}
		return false, 0, nil
	}

	if !hasNameHit && !hasPathTok {
		return false, 0, nil
	}
	return true, score, mergeSpans(parentSpans)
}

func matchTokensOnName(name, lower string, tokens []Token) (bool, float64, []Span) {
	if len(tokens) == 0 {
		return true, 500, nil
	}
	totalScore := 0.0
	var spans []Span

	stemLower := lower
	if dot := strings.LastIndexByte(lower, '.'); dot > 0 {
		stemLower = lower[:dot]
	}

	for _, t := range tokens {
		if t.IsPath {
			return false, 0, nil
		}
		if t.Negated {
			if t.IsWild {
				if MatchWildcard(t.Lower, lower) {
					return false, 0, nil
				}
			} else if strings.Contains(lower, t.Lower) {
				return false, 0, nil
			}
			continue
		}

		if t.IsWild {
			if !MatchWildcard(t.Lower, lower) {
				return false, 0, nil
			}
			totalScore += 620
			continue
		}

		if t.Exact {
			idx := strings.Index(lower, t.Lower)
			if idx < 0 {
				return false, 0, nil
			}
			totalScore += 720
			if lower == t.Lower {
				totalScore += 280
			}
			spans = append(spans, byteSpanToUTF16(name, idx, idx+len(t.Lower)))
			continue
		}

		if lower == t.Lower {
			totalScore += 1000
			spans = append(spans, Span{0, utf16Len(name)})
			continue
		}
		if stemLower == t.Lower {
			totalScore += 900
			spans = append(spans, byteSpanToUTF16(name, 0, len(stemLower)))
			continue
		}
		if idx := strings.Index(lower, t.Lower); idx >= 0 {
			if idx == 0 {
				totalScore += 760
			} else if isWordBoundaryBefore(name, idx) {
				totalScore += 640
			} else {
				totalScore += 520 - float64(minInt(idx, 40))*0.8
			}
			spans = append(spans, byteSpanToUTF16(name, idx, idx+len(t.Lower)))
			continue
		}

		if len(t.Lower) >= 2 && isASCII(t.Lower) {
			if fSpans, ok := fuzzyMatchUTF16(name, lower, t.Lower); ok {
				totalScore += 320
				spans = append(spans, fSpans...)
				continue
			}
		}

		return false, 0, nil
	}

	return true, totalScore, mergeSpans(spans)
}

func isWordBoundaryBefore(s string, byteIdx int) bool {
	if byteIdx <= 0 {
		return true
	}
	prev, _ := utf8.DecodeLastRuneInString(s[:byteIdx])
	cur, _ := utf8.DecodeRuneInString(s[byteIdx:])
	if prev == '_' || prev == '-' || prev == '.' || prev == ' ' || prev == '(' || prev == '[' {
		return true
	}
	if unicode.IsLower(prev) && unicode.IsUpper(cur) {
		return true
	}
	return false
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func fuzzyMatchUTF16(name, lower, needle string) ([]Span, bool) {
	if len(needle) == 0 {
		return nil, true
	}
	var spans []Span
	ni := 0
	u16Pos := 0
	for _, r := range name {
		lr := unicode.ToLower(r)
		rU16 := 1
		if r > 0xFFFF {
			rU16 = 2
		}
		if ni < len(needle) && lr == rune(needle[ni]) {
			spans = append(spans, Span{u16Pos, u16Pos + rU16})
			ni++
			if ni == len(needle) {
				return mergeSpans(spans), true
			}
		}
		u16Pos += rU16
	}
	return nil, false
}

func collectSubstringSpansUTF16(orig, lower string, needles []string) []Span {
	var spans []Span
	for _, n := range needles {
		if n == "" {
			continue
		}
		if idx := strings.Index(lower, n); idx >= 0 {
			spans = append(spans, byteSpanToUTF16(orig, idx, idx+len(n)))
		}
	}
	return mergeSpans(spans)
}

func byteSpanToUTF16(s string, startByte, endByte int) Span {
	if startByte < 0 {
		startByte = 0
	}
	if endByte > len(s) {
		endByte = len(s)
	}
	if startByte >= endByte {
		return Span{0, 0}
	}
	startU16 := utf16Len(s[:startByte])
	lenU16 := utf16Len(s[startByte:endByte])
	return Span{startU16, startU16 + lenU16}
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func mergeSpans(spans []Span) []Span {
	if len(spans) <= 1 {
		return spans
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i][0] != spans[j][0] {
			return spans[i][0] < spans[j][0]
		}
		return spans[i][1] < spans[j][1]
	})
	out := make([]Span, 0, len(spans))
	cur := spans[0]
	for i := 1; i < len(spans); i++ {
		if spans[i][0] <= cur[1] {
			if spans[i][1] > cur[1] {
				cur[1] = spans[i][1]
			}
		} else {
			out = append(out, cur)
			cur = spans[i]
		}
	}
	out = append(out, cur)
	return out
}

// FindSameName searches all volumes for files/folders sharing the exact filename of fullPath (excluding fullPath itself).
func FindSameName(eng *index.Engine, fullPath string, limit int) []Result {
	if eng == nil || fullPath == "" {
		return nil
	}
	if limit <= 0 {
		limit = 20
	}
	cleanTarget := strings.ToLower(filepath.Clean(fullPath))
	baseLower := strings.ToLower(filepath.Base(fullPath))
	if baseLower == "" {
		return nil
	}
	baseASCII := index.IsASCIIString(baseLower)

	vols := eng.Volumes()
	var results []Result
	var mu sync.Mutex
	var wg sync.WaitGroup

	for _, vol := range vols {
		v := vol
		wg.Add(1)
		go func() {
			defer wg.Done()
			v.RLock()
			defer v.RUnlock()
			for i := range v.Files {
				e := &v.Files[i]
				if e.Flags&index.FlagDeleted != 0 || int(e.NameLen) != len(baseLower) {
					continue
				}
				nb := v.NameBytesLocked(i)
				if baseASCII && e.Flags&index.FlagASCII != 0 {
					if !equalsFoldASCII(nb, baseLower) {
						continue
					}
				} else if !strings.EqualFold(string(nb), baseLower) {
					continue
				}
				fp := v.FullPathLocked(i)
				if strings.EqualFold(fp, cleanTarget) {
					continue
				}
				parentDir := v.DirPathLocked(e.ParentID)
				ext := ""
				isDir := e.Flags&index.FlagIsDir != 0
				if !isDir && e.ExtID > 0 && int(e.ExtID) < len(v.ExtTable) {
					ext = v.ExtTable[e.ExtID]
				}
				mu.Lock()
				if len(results) < limit {
					results = append(results, Result{
						Path:      fp,
						Name:      string(nb),
						ParentDir: parentDir,
						Ext:       ext,
						Size:      e.Size,
						ModTime:   int64(e.ModSec) * int64(time.Second),
						IsDir:     isDir,
						Drive:     v.Drive,
					})
				}
				mu.Unlock()
				if len(results) >= limit {
					return
				}
			}
		}()
	}
	wg.Wait()

	for i := range results {
		if results[i].Size == 0 && results[i].ModTime == 0 {
			results[i].Size, results[i].ModTime = index.StatAndCacheMeta(nil, -1, results[i].Path)
		}
	}
	sort.Slice(results, func(i, j int) bool {
		return len(results[i].Path) < len(results[j].Path)
	})
	return results
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
