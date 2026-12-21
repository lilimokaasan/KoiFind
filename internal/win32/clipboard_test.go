package win32

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeClipboardPathCandidate(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`"C:\Users\lhjer\test.txt"`, `C:\Users\lhjer\test.txt`},
		{`  file:///D:/KoimoeWorkSpace/app.css  `, `D:\KoimoeWorkSpace\app.css`},
		{`D:/foo/bar.png`, `D:\foo\bar.png`},
		{`just some plain search query`, ``},
		{`not_a_path.txt`, ``},
	}
	for _, tc := range cases {
		got := NormalizeClipboardPathCandidate(tc.in)
		if got != tc.want {
			t.Fatalf("NormalizeClipboardPathCandidate(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClipboardTextAndCFHDROPRoundTrip(t *testing.T) {
	// Test text round-trip.
	if err := WriteClipboardText("KoiFind Sakura Test"); err != nil {
		t.Fatalf("WriteClipboardText failed: %v", err)
	}
	got, err := ReadClipboard()
	if err != nil {
		t.Fatalf("ReadClipboard text failed: %v", err)
	}
	if got.Kind != "text" || got.Text != "KoiFind Sakura Test" || got.Seq == 0 || !got.FromSelf {
		t.Fatalf("unexpected text clipboard: %+v", got)
	}

	// Test CF_HDROP round-trip with real temp files.
	dir := t.TempDir()
	f1 := filepath.Join(dir, "sakura1.txt")
	f2 := filepath.Join(dir, "sakura2.png")
	if err := os.WriteFile(f1, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("2"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := WriteClipboardFiles([]string{f1, f2}); err != nil {
		t.Fatalf("WriteClipboardFiles failed: %v", err)
	}
	gotFiles, err := ReadClipboard()
	if err != nil {
		t.Fatalf("ReadClipboard CF_HDROP failed: %v", err)
	}
	if gotFiles.Kind != "files" || len(gotFiles.Paths) != 2 || gotFiles.Paths[0] != f1 || gotFiles.Paths[1] != f2 || gotFiles.Seq == 0 || !gotFiles.FromSelf {
		t.Fatalf("unexpected CF_HDROP clipboard: %+v", gotFiles)
	}

	// Test copied path text detection.
	if err := WriteClipboardText(`"` + f1 + `"`); err != nil {
		t.Fatalf("WriteClipboardText path failed: %v", err)
	}
	gotPathText, err := ReadClipboard()
	if err != nil {
		t.Fatalf("ReadClipboard path_text failed: %v", err)
	}
	if gotPathText.Kind != "path_text" || len(gotPathText.Paths) != 1 || gotPathText.Paths[0] != f1 || gotPathText.Seq == 0 || !gotPathText.FromSelf {
		t.Fatalf("unexpected path_text clipboard: %+v", gotPathText)
	}
}
