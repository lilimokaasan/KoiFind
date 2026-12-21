package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"koifind/internal/config"
	"koifind/internal/index"
	"koifind/internal/logging"
	"koifind/internal/preview"
	"koifind/internal/search"
	"koifind/internal/updater"
	"koifind/internal/win32"
)

// WindowController abstracts the native Win32 window operations for API handlers (nil in --web-only mode).
type WindowController interface {
	RunOnUI(fn func())
	ResizeHeight(logicalH int)
	Hide()
	StartDrag()
	SetPinned(pinned bool)
	UpdateAppearance(acrylic bool, theme string, pinned bool)
	Quit()
}

// ConfigApplyFunc is called after saving config so hotkey/autostart/window update immediately.
type ConfigApplyFunc func(prev, next config.Config)

// Server serves the embedded frontend and local JSON/SSE endpoints on 127.0.0.1.
type Server struct {
	token      string
	addr       string
	listener   net.Listener
	httpSrv    *http.Server
	assets     fs.FS
	cfgStore   *config.Store
	engine     *index.Engine
	history    *search.History
	updater    *updater.Manager
	win        WindowController
	appCtx     context.Context
	onConfig   ConfigApplyFunc
	onQuit     func()
	darkSystem bool
}

// Options configures the local HTTP server.
type Options struct {
	Port       int
	Assets     fs.FS
	CfgStore   *config.Store
	Engine     *index.Engine
	History    *search.History
	Updater    *updater.Manager
	AppCtx     context.Context
	OnConfig   ConfigApplyFunc
	OnQuit     func()
}

// NewServer binds 127.0.0.1:<Port> (0 for ephemeral) and initializes routes.
func NewServer(opts Options) (*Server, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", opts.Port))
	if err != nil {
		return nil, err
	}

	s := &Server{
		token:    hex.EncodeToString(tokenBytes),
		addr:     "http://" + ln.Addr().String(),
		listener: ln,
		assets:   opts.Assets,
		cfgStore: opts.CfgStore,
		engine:   opts.Engine,
		history:  opts.History,
		updater:  opts.Updater,
		appCtx:   opts.AppCtx,
		onConfig: opts.OnConfig,
		onQuit:   opts.OnQuit,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/search", s.authMiddleware(s.handleSearch))
	mux.HandleFunc("/api/clipboard", s.authMiddleware(s.handleClipboard))
	mux.HandleFunc("/api/locate", s.authMiddleware(s.handleLocate))
	mux.HandleFunc("/api/action", s.authMiddleware(s.handleAction))
	mux.HandleFunc("/api/preview", s.authMiddleware(s.handlePreview))
	mux.HandleFunc("/api/preview/image", s.authMiddleware(s.handlePreviewImage))
	mux.HandleFunc("/api/icon", s.authMiddleware(s.handleIcon))
	mux.HandleFunc("/api/status", s.authMiddleware(s.handleStatus))
	mux.HandleFunc("/api/events", s.authMiddleware(s.handleEvents))
	mux.HandleFunc("/api/config", s.authMiddleware(s.handleConfig))
	mux.HandleFunc("/api/index/rebuild", s.authMiddleware(s.handleRebuild))
	mux.HandleFunc("/api/service/install", s.authMiddleware(s.handleServiceInstall))
	mux.HandleFunc("/api/service/uninstall", s.authMiddleware(s.handleServiceUninstall))
	mux.HandleFunc("/api/update/status", s.authMiddleware(s.handleUpdateStatus))
	mux.HandleFunc("/api/update/check", s.authMiddleware(s.handleUpdateCheck))
	mux.HandleFunc("/api/update/install", s.authMiddleware(s.handleUpdateInstall))
	mux.HandleFunc("/api/window/resize", s.authMiddleware(s.handleWindowResize))
	mux.HandleFunc("/api/window/hide", s.authMiddleware(s.handleWindowHide))
	mux.HandleFunc("/api/window/drag", s.authMiddleware(s.handleWindowDrag))
	mux.HandleFunc("/api/window/pin", s.authMiddleware(s.handleWindowPin))
	mux.HandleFunc("/api/app/quit", s.authMiddleware(s.handleQuit))
	mux.HandleFunc("/", s.handleStatic)

	s.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	logging.SafeGo("http-server", func() {
		if err := s.httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			logging.Error("HTTP server error: %v", err)
		}
	})

	return s, nil
}

// SetWindow attaches the native window controller once created.
func (s *Server) SetWindow(win WindowController) {
	s.win = win
}

// URL returns the base URL (e.g. http://127.0.0.1:54321).
func (s *Server) URL() string {
	return s.addr
}

// Close shuts down the HTTP server gracefully.
func (s *Server) Close() {
	if s.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(ctx)
	}
}

func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && origin != s.addr {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		tok := r.Header.Get("X-KoiFind-Token")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		if tok != s.token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if s.assets == nil {
		http.Error(w, "ui assets not bundled", http.StatusNotFound)
		return
	}
	reqPath := strings.TrimPrefix(r.URL.Path, "/")
	if reqPath == "" {
		reqPath = "index.html"
	}
	data, err := fs.ReadFile(s.assets, reqPath)
	if err != nil {
		// SPA fallback to index.html
		data, err = fs.ReadFile(s.assets, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		reqPath = "index.html"
	}

	if reqPath == "index.html" {
		metaTag := fmt.Sprintf(`<meta name="koifind-token" content="%s">`, s.token)
		data = bytes.Replace(data, []byte("</head>"), []byte("  "+metaTag+"\n</head>"), 1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(data)
		return
	}

	ext := filepath.Ext(reqPath)
	ct := mime.TypeByExtension(ext)
	if ct == "" {
		switch ext {
		case ".js", ".mjs":
			ct = "application/javascript; charset=utf-8"
		case ".css":
			ct = "text/css; charset=utf-8"
		case ".svg":
			ct = "image/svg+xml"
		case ".png":
			ct = "image/png"
		default:
			ct = "application/octet-stream"
		}
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(data)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	cat := r.URL.Query().Get("category")
	limit := s.cfgStore.Get().MaxResults
	if rawLim := r.URL.Query().Get("limit"); rawLim != "" {
		if n, err := strconv.Atoi(rawLim); err == nil && n > 0 {
			limit = n
		}
	}
	resp := search.Search(s.engine, s.history, q, cat, limit)
	writeJSON(w, http.StatusOK, resp)
}

type locateResponse struct {
	Items           []index.ItemMeta `json:"items"`
	SameNameMatches []search.Result  `json:"sameNameMatches,omitempty"`
}

func (s *Server) locatePaths(paths []string) locateResponse {
	items := make([]index.ItemMeta, 0, len(paths))
	seen := make(map[string]bool)
	for _, raw := range paths {
		cleaned := filepath.Clean(strings.TrimSpace(raw))
		if cleaned == "" {
			continue
		}
		key := strings.ToLower(cleaned)
		if seen[key] {
			continue
		}
		seen[key] = true
		meta, err := s.engine.UpsertPath(cleaned)
		if err != nil {
			continue
		}
		items = append(items, meta)
	}
	var same []search.Result
	if len(items) > 0 {
		same = search.FindSameName(s.engine, items[0].Path, 18)
	}
	return locateResponse{
		Items:           items,
		SameNameMatches: same,
	}
}

func (s *Server) handleClipboard(w http.ResponseWriter, r *http.Request) {
	clip, err := win32.ReadClipboard()
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"kind": "empty",
		})
		return
	}
	if clip.Kind == "files" || clip.Kind == "path_text" {
		loc := s.locatePaths(clip.Paths)
		if len(loc.Items) > 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"kind":            clip.Kind,
				"paths":           clip.Paths,
				"items":           loc.Items,
				"sameNameMatches": loc.SameNameMatches,
				"seq":             clip.Seq,
				"fromSelf":        clip.FromSelf,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, clip)
}

func (s *Server) handleLocate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, s.locatePaths(body.Paths))
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Action string   `json:"action"`
		Path   string   `json:"path"`
		Paths  []string `json:"paths"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}

	target := filepath.Clean(strings.TrimSpace(req.Path))
	if target == "" && len(req.Paths) > 0 {
		target = filepath.Clean(strings.TrimSpace(req.Paths[0]))
	}

	var err error
	copiedText := ""
	shouldHide := false

	switch req.Action {
	case "open":
		err = win32.OpenFile(target)
		shouldHide = true
	case "reveal":
		err = win32.RevealInExplorer(target)
		shouldHide = true
	case "copy-path":
		if len(req.Paths) > 1 {
			copiedText = strings.Join(req.Paths, "\r\n")
		} else {
			copiedText = target
		}
		err = win32.WriteClipboardText(copiedText)
	case "copy-quoted-path":
		copiedText = `"` + target + `"`
		err = win32.WriteClipboardText(copiedText)
	case "copy-folder":
		copiedText = filepath.Dir(target)
		err = win32.WriteClipboardText(copiedText)
	case "copy-name":
		copiedText = filepath.Base(target)
		err = win32.WriteClipboardText(copiedText)
	case "copy-files":
		paths := req.Paths
		if len(paths) == 0 && target != "" {
			paths = []string{target}
		}
		err = win32.WriteClipboardFiles(paths)
	case "terminal":
		err = win32.OpenTerminal(target)
		shouldHide = true
	case "properties":
		err = win32.ShowProperties(target)
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}

	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}

	if target != "" && s.history != nil {
		if meta, uErr := s.engine.UpsertPath(target); uErr == nil {
			s.history.Record(meta)
		}
	}
	if shouldHide && s.win != nil && !s.cfgStore.Get().Pinned {
		s.win.RunOnUI(func() {
			s.win.Hide()
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"copiedText": copiedText,
	})
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	payload, err := preview.Inspect(p)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handlePreviewImage(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	if p == "" {
		http.NotFound(w, r)
		return
	}
	clean, mimeType, err := preview.ValidateImageFile(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(clean)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private, max-age=30")
	_, _ = io.Copy(w, f)
}

func (s *Server) handleIcon(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	ext := r.URL.Query().Get("ext")
	isDir := r.URL.Query().Get("dir") == "1"
	pngBytes, err := win32.GetIconPNG(p, ext, isDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(pngBytes)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.engine.Stats())
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch, unsub := s.engine.Subscribe()
	defer unsub()

	var updCh <-chan updater.Status
	if s.updater != nil {
		var updUnsub func()
		updCh, updUnsub = s.updater.Subscribe()
		defer updUnsub()
	}

	sendStats := func(st index.IndexStats) bool {
		b, err := json.Marshal(st)
		if err != nil {
			return false
		}
		_, err = fmt.Fprintf(w, "event: status\ndata: %s\n\n", b)
		if err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	sendUpdate := func(st updater.Status) bool {
		b, err := json.Marshal(st)
		if err != nil {
			return false
		}
		_, err = fmt.Fprintf(w, "event: update\ndata: %s\n\n", b)
		if err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	if !sendStats(s.engine.Stats()) {
		return
	}
	if s.updater != nil {
		if !sendUpdate(s.updater.Status()) {
			return
		}
	}

	var mu sync.Mutex
	pending := false
	var latest index.IndexStats
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case st := <-ch:
			mu.Lock()
			latest = st
			pending = true
			mu.Unlock()
		case ust, ok := <-updCh:
			if !ok {
				updCh = nil
				continue
			}
			if !sendUpdate(ust) {
				return
			}
		case <-ticker.C:
			mu.Lock()
			has := pending
			st := latest
			pending = false
			mu.Unlock()
			if has {
				if !sendStats(st) {
					return
				}
			}
		}
	}
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		cfg := s.cfgStore.Get()
		cfg.StartWithWindows = win32.IsAutoStartEnabled()
		writeJSON(w, http.StatusOK, map[string]any{
			"config":          cfg,
			"availableDrives": config.DetectFixedDrives(),
		})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	prev := s.cfgStore.Get()
	var next config.Config
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&next); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if err := s.cfgStore.Save(next); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	saved := s.cfgStore.Get()

	if saved.StartWithWindows != win32.IsAutoStartEnabled() {
		if err := win32.SetAutoStart(saved.StartWithWindows, ""); err != nil {
			logging.Warn("SetAutoStart failed: %v", err)
		}
	}
	if s.onConfig != nil {
		s.onConfig(prev, saved)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"config": saved,
	})
}

func (s *Server) handleRebuild(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.engine.Rebuild(s.appCtx, s.cfgStore.Get())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleServiceInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := win32.RunElevatedAndWait("--install-service"); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	s.engine.RefreshServiceStatus()
	s.engine.Rebuild(s.appCtx, s.cfgStore.Get())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": s.engine.Stats(),
	})
}

func (s *Server) handleServiceUninstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := win32.RunElevatedAndWait("--uninstall-service"); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	s.engine.RefreshServiceStatus()
	s.engine.Rebuild(s.appCtx, s.cfgStore.Get())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": s.engine.Stats(),
	})
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if s.updater == nil {
		writeJSON(w, http.StatusOK, updater.Status{
			CurrentVersion: updater.Version,
			Repo:           updater.DefaultRepo,
			Phase:          "idle",
		})
		return
	}
	writeJSON(w, http.StatusOK, s.updater.Status())
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.updater == nil {
		http.Error(w, "updater unavailable", http.StatusServiceUnavailable)
		return
	}
	st := s.updater.Check(r.Context())
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleUpdateInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.updater == nil {
		http.Error(w, "updater unavailable", http.StatusServiceUnavailable)
		return
	}
	st := s.updater.Status()
	if st.Phase == "downloading" || st.Phase == "verifying" || st.Phase == "applying" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
		return
	}
	if st.Phase == "ready" && st.DownloadedPath != "" {
		go func() {
			if err := s.updater.ApplyAndRestart(false); err != nil {
				logging.Error("Update apply failed: %v", err)
			}
		}()
	} else {
		go func() {
			if err := s.updater.DownloadAndApply(s.appCtx, false); err != nil {
				logging.Error("Update download/apply failed: %v", err)
			}
		}()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": s.updater.Status()})
}

func (s *Server) handleWindowResize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Height int `json:"height"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if s.win != nil && req.Height > 0 {
		h := req.Height
		s.win.RunOnUI(func() {
			s.win.ResizeHeight(h)
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleWindowHide(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.win != nil {
		s.win.RunOnUI(func() {
			s.win.Hide()
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleWindowDrag(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.win != nil {
		s.win.RunOnUI(func() {
			s.win.StartDrag()
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleWindowPin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Pinned bool `json:"pinned"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	cfg := s.cfgStore.Get()
	cfg.Pinned = req.Pinned
	_ = s.cfgStore.Save(cfg)
	if s.win != nil {
		p := req.Pinned
		s.win.RunOnUI(func() {
			s.win.SetPinned(p)
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pinned": req.Pinned})
}

func (s *Server) handleQuit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	if s.onQuit != nil {
		go s.onQuit()
	}
}
