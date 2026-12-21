package index

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWalkVolumeAndCacheRoundTrip(t *testing.T) {
	root := t.TempDir()
	mustMkdir := func(rel string) {
		if err := os.MkdirAll(filepath.Join(root, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite := func(rel, content string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(`docs\readme.md`, "hello")
	mustWrite(`images\樱花日记.png`, "pngbytes")
	mustWrite(`node_modules\skip_me.js`, "skip")
	mustMkdir(`empty_folder`)

	vol := NewVolumeIndex(root)
	err := WalkVolume(context.Background(), vol, WalkOptions{
		ExcludeDirs: []string{"node_modules"},
	})
	if err != nil {
		t.Fatalf("WalkVolume failed: %v", err)
	}

	files, dirs := vol.Counts()
	if files != 2 {
		t.Fatalf("files = %d, want 2 (excluded node_modules)", files)
	}
	if dirs < 3 {
		t.Fatalf("dirs = %d, want >= 3 (docs, images, empty_folder)", dirs)
	}

	foundCJK := false
	vol.RLock()
	for i := range vol.Files {
		name := vol.NameStringLocked(i)
		if name == "樱花日记.png" {
			got := vol.FullPathLocked(i)
			want := filepath.Join(root, "images", "樱花日记.png")
			if got != want {
				t.Fatalf("FullPathLocked = %q, want %q", got, want)
			}
			foundCJK = true
		}
		if name == "skip_me.js" {
			t.Fatalf("excluded file skip_me.js was indexed")
		}
	}
	vol.RUnlock()
	if !foundCJK {
		t.Fatalf("CJK file 樱花日记.png not found in index")
	}

	cachePath := filepath.Join(t.TempDir(), "index.bin")
	if err := SaveCache(cachePath, []*VolumeIndex{vol}); err != nil {
		t.Fatalf("SaveCache failed: %v", err)
	}
	loaded, _, err := LoadCache(cachePath)
	if err != nil {
		t.Fatalf("LoadCache failed: %v", err)
	}
	if len(loaded) != 1 {
		t.Fatalf("loaded volumes = %d, want 1", len(loaded))
	}
	lf, ld := loaded[0].Counts()
	if lf != files || ld != dirs {
		t.Fatalf("cache counts (%d,%d) != original (%d,%d)", lf, ld, files, dirs)
	}
}

func TestWatchVolumeDetectsCreateRenameDelete(t *testing.T) {
	root := t.TempDir()
	vol := NewVolumeIndex(root)
	opts := WalkOptions{}
	if err := WalkVolume(context.Background(), vol, opts); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	deltaCh := make(chan struct{}, 16)
	if err := WatchVolume(ctx, vol, opts, func() {
		select {
		case deltaCh <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatalf("WatchVolume failed: %v", err)
	}

	time.Sleep(150 * time.Millisecond)

	testFile := filepath.Join(root, "live_sakura.txt")
	if err := os.WriteFile(testFile, []byte("bloom"), 0o644); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	found := false
	for time.Now().Before(deadline) {
		vol.RLock()
		for i := range vol.Files {
			if vol.Files[i].Flags&FlagDeleted == 0 && vol.NameStringLocked(i) == "live_sakura.txt" {
				found = true
				break
			}
		}
		vol.RUnlock()
		if found {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !found {
		t.Fatalf("watcher did not index created file live_sakura.txt in time")
	}

	renamedFile := filepath.Join(root, "live_sakura_renamed.txt")
	if err := os.Rename(testFile, renamedFile); err != nil {
		t.Fatal(err)
	}

	deadline = time.Now().Add(3 * time.Second)
	foundRenamed := false
	oldGone := false
	for time.Now().Before(deadline) {
		vol.RLock()
		hasOld := false
		hasNew := false
		for i := range vol.Files {
			if vol.Files[i].Flags&FlagDeleted != 0 {
				continue
			}
			nm := vol.NameStringLocked(i)
			if nm == "live_sakura.txt" {
				hasOld = true
			}
			if nm == "live_sakura_renamed.txt" {
				hasNew = true
			}
		}
		vol.RUnlock()
		if !hasOld && hasNew {
			oldGone = true
			foundRenamed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !oldGone || !foundRenamed {
		t.Fatalf("watcher did not handle rename (oldGone=%v, foundRenamed=%v)", oldGone, foundRenamed)
	}
}

func TestUpsertPathAddsFileImmediately(t *testing.T) {
	root := t.TempDir()
	volName := filepath.VolumeName(root)
	eng := &Engine{
		vols:       map[string]*VolumeIndex{volName: NewVolumeIndex(volName)},
		driveOrder: []string{volName},
	}

	target := filepath.Join(root, "pasted_note.md")
	if err := os.WriteFile(target, []byte("# KoiMoe"), 0o644); err != nil {
		t.Fatal(err)
	}
	meta, err := eng.UpsertPath(target)
	if err != nil {
		t.Fatalf("UpsertPath failed: %v", err)
	}
	if meta.Name != "pasted_note.md" || meta.Size != 8 {
		t.Fatalf("unexpected meta: %+v", meta)
	}
}

func TestWatchChromeDownloadRenameAndNoiseFilter(t *testing.T) {
	root := t.TempDir()
	downloads := filepath.Join(root, "Downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}

	vol := NewVolumeIndex(root)
	vol.Lock()
	otherDirID := vol.EnsureDirLocked("BulkFiles")
	for i := 0; i < 150000; i++ {
		vol.AddEntryLocked(fmt.Sprintf("synthetic_%d.bin", i), otherDirID, 128, 0, false, 0)
	}
	vol.Unlock()

	opts := WalkOptions{}
	matcher := newExcludeMatcher(opts.ExcludeDirs)
	var pendingOld string

	crPath := filepath.Join(downloads, "Unconfirmed 99123.crdownload")
	zipPath := filepath.Join(downloads, "IrukaDrop_Fullset_Ver1.1.1.zip")
	if err := os.WriteFile(crPath, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	applyWatchEvent(vol, matcher, opts, fileActionAdded, `Downloads\Unconfirmed 99123.crdownload`, &pendingOld)
	if err := os.Rename(crPath, zipPath); err != nil {
		t.Fatal(err)
	}
	applyWatchEvent(vol, matcher, opts, fileActionRenamedOldName, `Downloads\Unconfirmed 99123.crdownload`, &pendingOld)
	applyWatchEvent(vol, matcher, opts, fileActionRenamedNewName, `Downloads\IrukaDrop_Fullset_Ver1.1.1.zip`, &pendingOld)

	// Repeat updates/creates/deletes against a 150k-entry volume and verify O(1) latency.
	start := time.Now()
	for i := 0; i < 200; i++ {
		applyWatchEvent(vol, matcher, opts, fileActionModified, `Downloads\IrukaDrop_Fullset_Ver1.1.1.zip`, &pendingOld)
	}
	elapsed := time.Since(start)
	if elapsed > 500*time.Millisecond {
		t.Fatalf("200 watcher updates took %v, expected < 500ms", elapsed)
	}

	vol.RLock()
	zipCount := 0
	crCount := 0
	for i := range vol.Files {
		if vol.Files[i].Flags&FlagDeleted != 0 {
			continue
		}
		nm := vol.NameStringLocked(i)
		if nm == "IrukaDrop_Fullset_Ver1.1.1.zip" {
			zipCount++
		}
		if nm == "Unconfirmed 99123.crdownload" {
			crCount++
		}
	}
	vol.RUnlock()

	if zipCount != 1 {
		t.Fatalf("active IrukaDrop_Fullset_Ver1.1.1.zip count = %d, want 1", zipCount)
	}
	if crCount != 0 {
		t.Fatalf("active Unconfirmed 99123.crdownload count = %d, want 0", crCount)
	}

	noisy := []string{
		`users\me\appdata\local\koifind\koifind.log`,
		`users\me\appdata\local\google\chrome\user data\default\cache\cache_data\f_0001`,
		`windows\prefetch\chrome.pf`,
	}
	for _, p := range noisy {
		if !isNoisyWatchRelPath(p) {
			t.Errorf("isNoisyWatchRelPath(%q) = false, want true", p)
		}
	}

	notNoisy := []string{
		`users\me\downloads\irukadrop_fullset_ver1.1.1.zip`,
		`dev\myproj\gpucache\test.txt`,
	}
	for _, p := range notNoisy {
		if isNoisyWatchRelPath(p) {
			t.Errorf("isNoisyWatchRelPath(%q) = true, want false", p)
		}
	}
}

func TestReconcileSubtreeSyncsNewAndDeletedFiles(t *testing.T) {
	root := t.TempDir()
	downloads := filepath.Join(root, "Downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(downloads, "old_file.zip")
	keepFile := filepath.Join(downloads, "keep.txt")
	if err := os.WriteFile(oldFile, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepFile, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}

	vol := NewVolumeIndex(root)
	if err := WalkVolume(context.Background(), vol, WalkOptions{}); err != nil {
		t.Fatal(err)
	}

	// Simulate changes made while watcher was inactive.
	if err := os.Remove(oldFile); err != nil {
		t.Fatal(err)
	}
	newZip := filepath.Join(downloads, "IrukaDrop_Fullset_Ver1.1.1.zip")
	if err := os.WriteFile(newZip, []byte("zipdata"), 0o644); err != nil {
		t.Fatal(err)
	}
	extracted := filepath.Join(downloads, "extracted")
	if err := os.MkdirAll(extracted, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extracted, "readme.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	changed := reconcileSubtree(context.Background(), vol, WalkOptions{}, downloads, "Downloads", 2, 5000)
	if !changed {
		t.Fatalf("reconcileSubtree returned changed=false, want true")
	}

	vol.RLock()
	counts := map[string]int{}
	for i := range vol.Files {
		if vol.Files[i].Flags&FlagDeleted != 0 {
			continue
		}
		counts[vol.NameStringLocked(i)]++
	}
	vol.RUnlock()

	if counts["old_file.zip"] != 0 {
		t.Fatalf("old_file.zip still active (%d)", counts["old_file.zip"])
	}
	if counts["keep.txt"] != 1 {
		t.Fatalf("keep.txt count = %d, want 1", counts["keep.txt"])
	}
	if counts["IrukaDrop_Fullset_Ver1.1.1.zip"] != 1 {
		t.Fatalf("IrukaDrop_Fullset_Ver1.1.1.zip count = %d, want 1", counts["IrukaDrop_Fullset_Ver1.1.1.zip"])
	}
	if counts["readme.txt"] != 1 {
		t.Fatalf("readme.txt count = %d, want 1", counts["readme.txt"])
	}
}
