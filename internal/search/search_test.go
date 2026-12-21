package search

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"koifind/internal/config"
	"koifind/internal/index"
)

func TestParseQueryOperators(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	q := ParseQuery(`d: ext:png;jpg folder: !node_modules "sakura diary" size:>1mb dm:today`, "all", now)

	if !q.Drives["D:"] {
		t.Fatalf("expected drive D: filter")
	}
	if !q.Exts[".png"] || !q.Exts[".jpg"] {
		t.Fatalf("expected .png and .jpg ext filters, got %v", q.Exts)
	}
	if !q.OnlyFolders {
		t.Fatalf("expected OnlyFolders = true")
	}
	if q.MinSize != 1024*1024+1 {
		t.Fatalf("MinSize = %d", q.MinSize)
	}
	if q.ModAfter == 0 {
		t.Fatalf("ModAfter should be set for dm:today")
	}
	if len(q.Tokens) != 2 || !q.Tokens[0].Negated || !q.Tokens[1].Exact || q.Tokens[1].Lower != "sakura diary" {
		t.Fatalf("unexpected tokens: %+v", q.Tokens)
	}
}

func TestSearchRankingCJKAndFindSameName(t *testing.T) {
	root := t.TempDir()
	files := []string{
		`a\app.css`,
		`b\sub\app.css`,
		`b\app_extra.css`,
		`c\樱花笔记.md`,
		`c\notes\my_sakura_readme.txt`,
	}
	for _, rel := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("koimoe"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	vol := index.NewVolumeIndex(root)
	if err := index.WalkVolume(context.Background(), vol, index.WalkOptions{}); err != nil {
		t.Fatal(err)
	}

	// Build an Engine containing our single test volume directly.
	cfg := config.DefaultConfig()
	cfg.Drives = []string{vol.Drive}
	eng := index.NewEngine(cfg, "", false)
	// Inject vol via UpsertPath/Volumes compatibility: easiest is using a temp drive letter mapping or direct volumes.
	// Wait: Engine keys vols by strings.ToUpper(strings.TrimRight(d, `\`)). Let's test via UpsertPath on actual drive!
	// Even cleaner: let's add a helper or test with real UpsertPath or test searchVolume directly plus FindSameName via UpsertPath.
	for _, rel := range files {
		if _, err := eng.UpsertPath(filepath.Join(root, rel)); err != nil {
			t.Fatal(err)
		}
	}

	// Ensure real drive volume exists in eng for UpsertPath.
	drive := filepath.VolumeName(root)
	cfg2 := config.DefaultConfig()
	cfg2.Drives = []string{drive}
	eng2 := index.NewEngine(cfg2, "", false)
	for _, rel := range files {
		if _, err := eng2.UpsertPath(filepath.Join(root, rel)); err != nil {
			t.Fatal(err)
		}
	}

	// Search exact "app.css" -> exact match should outrank "app_extra.css".
	resp := Search(eng2, nil, filepath.Base(root)+" app.css", "all", 20)
	_ = resp

	respExact := Search(eng2, nil, "app.css path:"+filepath.Base(root), "all", 20)
	if len(respExact.Results) < 2 {
		t.Fatalf("expected >= 2 results for app.css, got %d", len(respExact.Results))
	}
	if respExact.Results[0].Name != "app.css" {
		t.Fatalf("top result = %q, want exact match app.css", respExact.Results[0].Name)
	}
	if len(respExact.Results[0].NameSpans) == 0 {
		t.Fatalf("expected non-empty NameSpans on top result")
	}

	// CJK search with UTF-16 span accuracy.
	respCJK := Search(eng2, nil, "樱花 path:"+filepath.Base(root), "all", 20)
	if len(respCJK.Results) != 1 || respCJK.Results[0].Name != "樱花笔记.md" {
		t.Fatalf("unexpected CJK results: %+v", respCJK.Results)
	}
	if respCJK.Results[0].NameSpans[0] != (Span{0, 2}) {
		t.Fatalf("CJK NameSpans = %v, want [{0 2}]", respCJK.Results[0].NameSpans)
	}

	// FindSameName should find the other copy of app.css while excluding the target path.
	targetCopy := filepath.Join(root, `a\app.css`)
	same := FindSameName(eng2, targetCopy, 10)
	foundOther := false
	wantOther := filepath.Join(root, `b\sub\app.css`)
	for _, r := range same {
		if r.Path == targetCopy {
			t.Fatalf("FindSameName should exclude the target path itself")
		}
		if r.Path == wantOther {
			foundOther = true
		}
	}
	if !foundOther {
		t.Fatalf("FindSameName did not find %q in %+v", wantOther, same)
	}

	// Multi-token path + filename matching ("sub app.css" -> b\sub\app.css).
	respSplit := Search(eng2, nil, "sub app.css path:"+filepath.Base(root), "all", 20)
	if len(respSplit.Results) == 0 || respSplit.Results[0].Path != wantOther {
		t.Fatalf("expected top split path+name match %q, got %+v", wantOther, respSplit.Results)
	}
	if len(respSplit.Results[0].NameSpans) == 0 || len(respSplit.Results[0].ParentSpans) == 0 {
		t.Fatalf("expected both NameSpans and ParentSpans, got name=%v parent=%v", respSplit.Results[0].NameSpans, respSplit.Results[0].ParentSpans)
	}
}
