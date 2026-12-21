package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCompareVersionsAndIsNewer(t *testing.T) {
	cases := []struct {
		current string
		latest  string
		newer   bool
	}{
		{"v1.0.0", "v1.0.1", true},
		{"v1.2.0", "v1.10.0", true},
		{"1.0.0", "v1.0.1", true},
		{"v1.0.0-beta.1", "v1.0.0", true},
		{"v1.0.0", "v1.0.0-beta.1", false},
		{"v1.0.0", "v1.0.0", false},
		{"v1.2.0", "v1.1.9", false},
		{"v1.0.0", "", false},
	}
	for _, tc := range cases {
		got := IsNewer(tc.current, tc.latest)
		if got != tc.newer {
			t.Fatalf("IsNewer(%q, %q) = %v, want %v", tc.current, tc.latest, got, tc.newer)
		}
	}
}

func TestCheckGitHubReleaseStates(t *testing.T) {
	var respCode int
	var respBody any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(respCode)
		if respBody != nil {
			_ = json.NewEncoder(w).Encode(respBody)
		}
	}))
	defer srv.Close()

	mgr := NewManager("lilimokaasan/KoiFind", "v1.0.0")
	mgr.apiBase = srv.URL

	// 1. Newer release with KoiFind.exe + checksum
	respCode = http.StatusOK
	respBody = githubRelease{
		TagName: "v1.1.0",
		Name:    "KoiFind v1.1.0",
		Body:    "New pastel themes!",
		HTMLURL: "https://github.com/lilimokaasan/KoiFind/releases/tag/v1.1.0",
		Assets: []githubAsset{
			{Name: "KoiFind.exe", BrowserDownloadURL: srv.URL + "/KoiFind.exe", Size: 1234},
			{Name: "KoiFind.exe.sha256", BrowserDownloadURL: srv.URL + "/KoiFind.exe.sha256", Size: 80},
		},
	}
	st := mgr.Check(context.Background())
	if st.Phase != "available" || !st.UpdateAvailable || st.LatestVersion != "v1.1.0" {
		t.Fatalf("expected available v1.1.0, got %+v", st)
	}
	if st.AssetName != "KoiFind.exe" || st.ChecksumURL == "" {
		t.Fatalf("expected exe and checksum assets, got %+v", st)
	}

	// 2. Up-to-date
	respBody = githubRelease{
		TagName: "v1.0.0",
		Assets: []githubAsset{
			{Name: "KoiFind.exe", BrowserDownloadURL: srv.URL + "/KoiFind.exe", Size: 1234},
		},
	}
	st = mgr.Check(context.Background())
	if st.Phase != "up-to-date" || st.UpdateAvailable {
		t.Fatalf("expected up-to-date, got %+v", st)
	}

	// 3. No releases (404)
	respCode = http.StatusNotFound
	respBody = nil
	st = mgr.Check(context.Background())
	if st.Phase != "up-to-date" || st.UpdateAvailable {
		t.Fatalf("expected up-to-date on 404, got %+v", st)
	}
}

func TestDownloadVerification(t *testing.T) {
	validExe := make([]byte, 256)
	validExe[0] = 'M'
	validExe[1] = 'Z'
	sum := sha256.Sum256(validExe)
	validSumText := hex.EncodeToString(sum[:]) + "  KoiFind.exe\n"

	badSumText := "0000000000000000000000000000000000000000000000000000000000000000  KoiFind.exe\n"
	invalidPE := make([]byte, 256)
	copy(invalidPE, "NOTANEXE")

	var curBin []byte
	var curSum string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/lilimokaasan/KoiFind/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v1.1.0",
				Assets: []githubAsset{
					{Name: "KoiFind.exe", BrowserDownloadURL: srv.URL + "/dl/KoiFind.exe", Size: int64(len(curBin))},
					{Name: "KoiFind.exe.sha256", BrowserDownloadURL: srv.URL + "/dl/KoiFind.exe.sha256", Size: int64(len(curSum))},
				},
			})
		case "/dl/KoiFind.exe":
			_, _ = w.Write(curBin)
		case "/dl/KoiFind.exe.sha256":
			_, _ = w.Write([]byte(curSum))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	fakeExe := filepath.Join(dir, "KoiFind.exe")
	tmpPath := filepath.Join(dir, "KoiFind.exe.update.tmp")

	newMgr := func() *Manager {
		m := NewManager("lilimokaasan/KoiFind", "v1.0.0")
		m.apiBase = srv.URL
		m.minBinaryBytes = 64
		m.exePathFn = func() (string, error) { return fakeExe, nil }
		return m
	}

	// 1. Valid MZ + matching SHA-256
	curBin = validExe
	curSum = validSumText
	m := newMgr()
	gotPath, err := m.Download(context.Background())
	if err != nil {
		t.Fatalf("expected valid download, got err: %v", err)
	}
	if gotPath != tmpPath || m.Status().Phase != "ready" {
		t.Fatalf("unexpected ready state: path=%q status=%+v", gotPath, m.Status())
	}

	// 2. Checksum mismatch must fail and delete staging file
	curBin = validExe
	curSum = badSumText
	m = newMgr()
	if _, err := m.Download(context.Background()); err == nil {
		t.Fatalf("expected checksum mismatch error")
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatalf("expected staging file removed on checksum mismatch")
	}

	// 3. Invalid PE header must fail and delete staging file
	curBin = invalidPE
	curSum = ""
	m = newMgr()
	m.Check(context.Background())
	m.setStatus(func(s *Status) { s.ChecksumURL = "" })
	if _, err := m.Download(context.Background()); err == nil {
		t.Fatalf("expected invalid PE error")
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Fatalf("expected staging file removed on invalid PE")
	}
}
