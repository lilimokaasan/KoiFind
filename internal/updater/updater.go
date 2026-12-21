package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"koifind/internal/logging"
)

const (
	defaultAPIBase        = "https://api.github.com"
	defaultMinBinaryBytes = 100 * 1024
)

// Status represents the live state of the GitHub auto-updater.
type Status struct {
	CurrentVersion  string `json:"currentVersion"`
	Repo            string `json:"repo"`
	Phase           string `json:"phase"` // "idle", "checking", "available", "up-to-date", "downloading", "verifying", "ready", "applying", "error"
	LatestVersion   string `json:"latestVersion,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable"`
	ReleaseName     string `json:"releaseName,omitempty"`
	ReleaseNotes    string `json:"releaseNotes,omitempty"`
	ReleaseURL      string `json:"releaseUrl,omitempty"`
	PublishedAt     string `json:"publishedAt,omitempty"`
	AssetName       string `json:"assetName,omitempty"`
	AssetURL        string `json:"assetUrl,omitempty"`
	AssetSize       int64  `json:"assetSize,omitempty"`
	ChecksumURL     string `json:"checksumUrl,omitempty"`
	BytesDownloaded int64  `json:"bytesDownloaded,omitempty"`
	TotalBytes      int64  `json:"totalBytes,omitempty"`
	Percent         int    `json:"percent,omitempty"`
	DownloadedPath  string `json:"-"`
	CheckedAt       int64  `json:"checkedAt,omitempty"`
	Error           string `json:"error,omitempty"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	Body        string        `json:"body"`
	HTMLURL     string        `json:"html_url"`
	PublishedAt string        `json:"published_at"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// Manager coordinates checking, downloading, verifying, and applying GitHub releases.
type Manager struct {
	repo           string
	version        string
	apiBase        string
	apiClient      *http.Client
	downloadClient *http.Client
	minBinaryBytes int64
	exePathFn      func() (string, error)

	mu              sync.RWMutex
	status          Status
	subs            map[chan Status]struct{}
	isHidden        func() bool
	onBeforeRestart func()
	onQuit          func()
}

// NewManager creates a GitHub release updater manager.
func NewManager(repo, version string) *Manager {
	if strings.TrimSpace(repo) == "" {
		repo = DefaultRepo
	}
	if strings.TrimSpace(version) == "" {
		version = Version
	}
	return &Manager{
		repo:    repo,
		version: version,
		apiBase: defaultAPIBase,
		apiClient: &http.Client{
			Timeout: 15 * time.Second,
		},
		downloadClient: &http.Client{},
		minBinaryBytes: defaultMinBinaryBytes,
		exePathFn:      os.Executable,
		status: Status{
			CurrentVersion: version,
			Repo:           repo,
			Phase:          "idle",
		},
		subs: make(map[chan Status]struct{}),
	}
}

// SetLifecycleHooks attaches app lifecycle callbacks used during silent/interactive updates.
func (m *Manager) SetLifecycleHooks(isHidden func() bool, onBeforeRestart func(), onQuit func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.isHidden = isHidden
	m.onBeforeRestart = onBeforeRestart
	m.onQuit = onQuit
}

// Status returns a snapshot of the current updater state.
func (m *Manager) Status() Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// Subscribe registers a listener receiving updater status updates.
func (m *Manager) Subscribe() (<-chan Status, func()) {
	ch := make(chan Status, 8)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		if _, ok := m.subs[ch]; ok {
			delete(m.subs, ch)
			close(ch)
		}
		m.mu.Unlock()
	}
}

func (m *Manager) broadcastLocked() {
	snap := m.status
	for ch := range m.subs {
		select {
		case ch <- snap:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- snap:
			default:
			}
		}
	}
}

func (m *Manager) setStatus(fn func(*Status)) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(&m.status)
	m.broadcastLocked()
	return m.status
}

func (m *Manager) targetExePath() (string, error) {
	if m.exePathFn != nil {
		return m.exePathFn()
	}
	return os.Executable()
}

func (m *Manager) userAgent() string {
	return "KoiFind/" + m.version
}

func selectReleaseAssets(assets []githubAsset) (exe githubAsset, checksum githubAsset) {
	for _, a := range assets {
		lower := strings.ToLower(strings.TrimSpace(a.Name))
		if lower == "koifind.exe" {
			exe = a
			break
		}
	}
	if exe.BrowserDownloadURL == "" {
		for _, a := range assets {
			lower := strings.ToLower(strings.TrimSpace(a.Name))
			if strings.HasSuffix(lower, ".exe") && strings.Contains(lower, "koifind") {
				exe = a
				break
			}
		}
	}
	if exe.BrowserDownloadURL == "" {
		for _, a := range assets {
			lower := strings.ToLower(strings.TrimSpace(a.Name))
			if strings.HasSuffix(lower, ".exe") {
				exe = a
				break
			}
		}
	}
	for _, a := range assets {
		lower := strings.ToLower(strings.TrimSpace(a.Name))
		if lower == "koifind.exe.sha256" || lower == "sha256sums.txt" {
			checksum = a
			break
		}
	}
	return exe, checksum
}

// Check queries GitHub Releases for the latest release of m.repo.
func (m *Manager) Check(ctx context.Context) Status {
	m.mu.RLock()
	phase := m.status.Phase
	m.mu.RUnlock()
	if phase == "downloading" || phase == "verifying" || phase == "applying" || phase == "checking" {
		return m.Status()
	}

	m.setStatus(func(s *Status) {
		s.Phase = "checking"
		s.Error = ""
	})

	url := strings.TrimRight(m.apiBase, "/") + "/repos/" + m.repo + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
			s.CheckedAt = time.Now().Unix()
		})
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", m.userAgent())

	resp, err := m.apiClient.Do(req)
	if err != nil {
		return m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = fmt.Sprintf("Failed to check GitHub: %v", err)
			s.CheckedAt = time.Now().Unix()
		})
	}
	defer resp.Body.Close()

	nowUnix := time.Now().Unix()
	if resp.StatusCode == http.StatusNotFound {
		return m.setStatus(func(s *Status) {
			s.Phase = "up-to-date"
			s.UpdateAvailable = false
			s.LatestVersion = m.version
			s.Error = ""
			s.CheckedAt = nowUnix
		})
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := fmt.Sprintf("GitHub API returned HTTP %d", resp.StatusCode)
		if len(body) > 0 && resp.StatusCode == http.StatusForbidden {
			msg = "GitHub API rate limit reached; try again later"
		}
		return m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = msg
			s.CheckedAt = nowUnix
		})
	}

	var rel githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel); err != nil {
		return m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = fmt.Sprintf("Invalid release metadata: %v", err)
			s.CheckedAt = nowUnix
		})
	}

	exeAsset, sumAsset := selectReleaseAssets(rel.Assets)
	avail := !rel.Draft && IsNewer(m.version, rel.TagName) && exeAsset.BrowserDownloadURL != ""

	return m.setStatus(func(s *Status) {
		s.LatestVersion = rel.TagName
		s.UpdateAvailable = avail
		s.ReleaseName = rel.Name
		s.ReleaseNotes = strings.TrimSpace(rel.Body)
		s.ReleaseURL = rel.HTMLURL
		s.PublishedAt = rel.PublishedAt
		s.AssetName = exeAsset.Name
		s.AssetURL = exeAsset.BrowserDownloadURL
		s.AssetSize = exeAsset.Size
		s.ChecksumURL = sumAsset.BrowserDownloadURL
		s.Error = ""
		s.CheckedAt = nowUnix
		if avail {
			if s.Phase == "ready" && s.DownloadedPath != "" {
				if _, stErr := os.Stat(s.DownloadedPath); stErr == nil {
					return
				}
			}
			s.Phase = "available"
		} else {
			s.Phase = "up-to-date"
		}
	})
}

func (m *Manager) fetchExpectedSHA256(ctx context.Context, checksumURL, assetName string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", m.userAgent())

	resp, err := m.apiClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("checksum HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}
	return parseSHA256ForAsset(string(raw), assetName)
}

func parseSHA256ForAsset(content, assetName string) (string, error) {
	target := strings.ToLower(strings.TrimSpace(assetName))
	var firstHash string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		h := strings.ToLower(fields[0])
		if len(h) != 64 || !isHexString(h) {
			continue
		}
		if firstHash == "" {
			firstHash = h
		}
		if len(fields) == 1 {
			return h, nil
		}
		fileName := strings.ToLower(strings.TrimPrefix(fields[len(fields)-1], "*"))
		fileName = filepath.Base(fileName)
		if target == "" || fileName == target {
			return h, nil
		}
	}
	if firstHash != "" {
		return firstHash, nil
	}
	return "", errors.New("no valid SHA-256 digest found in checksum file")
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// Download streams the latest release executable to a staging file, validates its PE header and SHA-256 checksum.
func (m *Manager) Download(ctx context.Context) (string, error) {
	st := m.Status()
	if st.Phase == "ready" && st.DownloadedPath != "" {
		if _, err := os.Stat(st.DownloadedPath); err == nil {
			return st.DownloadedPath, nil
		}
	}
	if st.AssetURL == "" || !st.UpdateAvailable {
		st = m.Check(ctx)
		if st.Phase == "error" {
			return "", errors.New(st.Error)
		}
		if !st.UpdateAvailable || st.AssetURL == "" {
			return "", errors.New("no update available")
		}
	}

	exePath, err := m.targetExePath()
	if err != nil {
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
		})
		return "", err
	}
	tmpPath := filepath.Join(filepath.Dir(exePath), "KoiFind.exe.update.tmp")
	_ = os.Remove(tmpPath)

	m.setStatus(func(s *Status) {
		s.Phase = "downloading"
		s.BytesDownloaded = 0
		s.TotalBytes = st.AssetSize
		s.Percent = 0
		s.Error = ""
		s.DownloadedPath = ""
	})

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, st.AssetURL, nil)
	if err != nil {
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
		})
		return "", err
	}
	req.Header.Set("User-Agent", m.userAgent())

	resp, err := m.downloadClient.Do(req)
	if err != nil {
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = fmt.Sprintf("Download failed: %v", err)
		})
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("download returned HTTP %d", resp.StatusCode)
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
		})
		return "", err
	}

	total := resp.ContentLength
	if total <= 0 {
		total = st.AssetSize
	}

	outFile, err := os.Create(tmpPath)
	if err != nil {
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = fmt.Sprintf("Cannot create staging file: %v", err)
		})
		return "", err
	}

	hasher := sha256.New()
	writer := io.MultiWriter(outFile, hasher)
	buf := make([]byte, 32*1024)
	var downloaded int64
	lastBroadcast := time.Now()
	lastPct := -1

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, wErr := writer.Write(buf[:n]); wErr != nil {
				_ = outFile.Close()
				_ = os.Remove(tmpPath)
				m.setStatus(func(s *Status) {
					s.Phase = "error"
					s.Error = fmt.Sprintf("Write failed: %v", wErr)
				})
				return "", wErr
			}
			downloaded += int64(n)
			pct := 0
			if total > 0 {
				pct = int(downloaded * 100 / total)
				if pct > 100 {
					pct = 100
				}
			}
			if time.Since(lastBroadcast) >= 120*time.Millisecond || pct >= lastPct+2 {
				lastBroadcast = time.Now()
				lastPct = pct
				dl := downloaded
				tt := total
				p := pct
				m.setStatus(func(s *Status) {
					s.BytesDownloaded = dl
					s.TotalBytes = tt
					s.Percent = p
				})
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = outFile.Close()
			_ = os.Remove(tmpPath)
			m.setStatus(func(s *Status) {
				s.Phase = "error"
				s.Error = fmt.Sprintf("Download interrupted: %v", readErr)
			})
			return "", readErr
		}
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
		})
		return "", err
	}

	m.setStatus(func(s *Status) {
		s.Phase = "verifying"
		s.BytesDownloaded = downloaded
		s.TotalBytes = total
		s.Percent = 100
	})

	if downloaded < m.minBinaryBytes {
		_ = os.Remove(tmpPath)
		err := fmt.Errorf("downloaded file too small (%d bytes)", downloaded)
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
		})
		return "", err
	}

	fCheck, err := os.Open(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
		})
		return "", err
	}
	var magic [2]byte
	_, magicErr := io.ReadFull(fCheck, magic[:])
	_ = fCheck.Close()
	if magicErr != nil || magic[0] != 'M' || magic[1] != 'Z' {
		_ = os.Remove(tmpPath)
		err := errors.New("downloaded file is not a valid Windows executable")
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = err.Error()
		})
		return "", err
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if st.ChecksumURL != "" {
		expected, cErr := m.fetchExpectedSHA256(ctx, st.ChecksumURL, st.AssetName)
		if cErr != nil {
			_ = os.Remove(tmpPath)
			err := fmt.Errorf("checksum verification failed: %v", cErr)
			m.setStatus(func(s *Status) {
				s.Phase = "error"
				s.Error = err.Error()
			})
			return "", err
		}
		if !strings.EqualFold(actualHash, expected) {
			_ = os.Remove(tmpPath)
			err := errors.New("SHA-256 checksum mismatch; download discarded")
			m.setStatus(func(s *Status) {
				s.Phase = "error"
				s.Error = err.Error()
			})
			return "", err
		}
	}

	m.setStatus(func(s *Status) {
		s.Phase = "ready"
		s.DownloadedPath = tmpPath
		s.BytesDownloaded = downloaded
		s.TotalBytes = downloaded
		s.Percent = 100
		s.Error = ""
	})
	logging.Info("Update %s verified and ready at %s", st.LatestVersion, tmpPath)
	return tmpPath, nil
}

// DownloadAndApply downloads the latest release and restarts KoiFind into the new binary.
func (m *Manager) DownloadAndApply(ctx context.Context, startHidden bool) error {
	if _, err := m.Download(ctx); err != nil {
		return err
	}
	return m.ApplyAndRestart(startHidden)
}

// StartBackgroundLoop periodically checks GitHub Releases and optionally downloads/applies updates silently.
func (m *Manager) StartBackgroundLoop(ctx context.Context, getAutoFlags func() (autoCheck, autoInstall bool)) {
	logging.SafeGo("github-updater", func() {
		runOnce := func() {
			autoCheck, autoInstall := getAutoFlags()
			if !autoCheck {
				return
			}
			st := m.Check(ctx)
			if !st.UpdateAvailable || !autoInstall {
				return
			}
			if _, err := m.Download(ctx); err != nil {
				logging.Warn("Auto-update download failed: %v", err)
				return
			}
			m.mu.RLock()
			isHidFn := m.isHidden
			m.mu.RUnlock()
			if isHidFn != nil && isHidFn() {
				logging.Info("Applying downloaded update %s silently while hidden", st.LatestVersion)
				if err := m.ApplyAndRestart(true); err != nil {
					logging.Warn("Auto-update apply failed: %v", err)
				}
			}
		}

		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			runOnce()
		}

		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runOnce()
			}
		}
	})
}
