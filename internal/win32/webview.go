package win32

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
	"koifind/internal/logging"
)

const (
	vkEscape = 0x1B
	vkF5     = 0x74
	vkF12    = 0x7B
)

var iidICoreWebView2File = windows.GUID{
	Data1: 0xf2c19559,
	Data2: 0x6bc1,
	Data3: 0x4583,
	Data4: [8]byte{0xa7, 0x57, 0x90, 0x02, 0x1b, 0xe9, 0xae, 0xf0},
}

// WebViewHost wraps wailsapp/go-webview2's edge.Chromium with KoiFind hooks.
type WebViewHost struct {
	chromium *edge.Chromium
	debug    bool
	url      string
	onDrop   func(paths []string)
	onEsc    func()
	onReady  func()
}

func newWebViewHost(hwnd windows.Handle, url string, debug bool, onDrop func([]string), onEsc func(), onReady func()) (*WebViewHost, error) {
	dataPath := ""
	if dir, err := logging.DataDir(); err == nil {
		dataPath = filepath.Join(dir, "WebView2Data")
		_ = os.MkdirAll(dataPath, 0o755)
	}

	cr := edge.NewChromium()
	cr.DataPath = dataPath

	host := &WebViewHost{
		chromium: cr,
		debug:    debug,
		url:      url,
		onDrop:   onDrop,
		onEsc:    onEsc,
		onReady:  onReady,
	}

	cr.SetErrorCallback(func(err error) {
		logging.Error("WebView2 error: %v", err)
	})

	cr.AcceleratorKeyCallback = func(vk uint) bool {
		if vk == vkEscape {
			if host.onEsc != nil {
				host.onEsc()
			}
			return true
		}
		if vk == vkF5 {
			return true // suppress F5 reload
		}
		if vk == vkF12 && !host.debug {
			return true // suppress DevTools unless debug
		}
		return false
	}

	cr.MessageWithAdditionalObjectsCallback = func(message string, _ *edge.ICoreWebView2, args *edge.ICoreWebView2WebMessageReceivedEventArgs) {
		host.handleAdditionalObjectsDrop(message, args)
	}

	cr.NavigationCompletedCallback = func(_ *edge.ICoreWebView2, _ *edge.ICoreWebView2NavigationCompletedEventArgs) {
		logging.Info("WebView2 NavigationCompleted")
		if host.onReady != nil {
			cb := host.onReady
			host.onReady = nil
			cb()
		}
	}

	cr.ProcessFailedCallback = func(_ *edge.ICoreWebView2, args *edge.ICoreWebView2ProcessFailedEventArgs) {
		kind, _ := args.GetProcessFailedKind()
		logging.Error("WebView2 process failed (kind=%v), recovering via reload", kind)
		if host.url != "" {
			cr.Navigate(host.url)
		}
	}

	if !cr.Embed(uintptr(hwnd)) {
		return nil, fmt.Errorf("failed to embed WebView2")
	}

	if settings, err := cr.GetSettings(); err == nil && settings != nil {
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutAreDefaultContextMenusEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
		_ = settings.PutAreDevToolsEnabled(debug)
		_ = settings.PutAreDefaultScriptDialogsEnabled(false)
	}

	// Inject helper so DOM drop can pass File objects via postMessageWithAdditionalObjects.
	cr.Init(`window.__koifindPostDrop = function(files) {
		try {
			if (window.chrome && window.chrome.webview && window.chrome.webview.postMessageWithAdditionalObjects) {
				window.chrome.webview.postMessageWithAdditionalObjects("koifind:drop", files);
				return true;
			}
		} catch (e) {}
		return false;
	};`)

	cr.Resize()
	return host, nil
}

func (h *WebViewHost) Navigate() {
	if h != nil && h.chromium != nil && h.url != "" {
		h.chromium.Navigate(h.url)
	}
}

func (h *WebViewHost) Show() {
	if h != nil && h.chromium != nil {
		_ = h.chromium.Show()
	}
}

func (h *WebViewHost) Hide() {
	if h != nil && h.chromium != nil {
		_ = h.chromium.Hide()
	}
}

func (h *WebViewHost) handleAdditionalObjectsDrop(message string, args *edge.ICoreWebView2WebMessageReceivedEventArgs) {
	if message != "koifind:drop" || h.onDrop == nil {
		return
	}
	col, err := args.GetAdditionalObjects()
	if err != nil || col == nil {
		return
	}
	count, err := col.GetCount()
	if err != nil || count == 0 {
		return
	}
	var paths []string
	for i := uint32(0); i < count; i++ {
		unkRaw, err := col.GetValueAtIndex(i)
		if err != nil || unkRaw == nil {
			continue
		}
		unk := (*edge.IUnknown)(unsafe.Pointer(unkRaw))
		var fileObj *edge.ICoreWebView2File
		hr, _, _ := unk.Vtbl.QueryInterface.Call(
			uintptr(unsafe.Pointer(unk)),
			uintptr(unsafe.Pointer(&iidICoreWebView2File)),
			uintptr(unsafe.Pointer(&fileObj)),
		)
		unk.Vtbl.Release.Call(uintptr(unsafe.Pointer(unk)))
		if windows.Handle(hr) == windows.S_OK && fileObj != nil {
			p, pErr := fileObj.GetPath()
			fileObj.Release()
			if pErr == nil && p != "" {
				paths = append(paths, p)
			}
		}
	}
	if len(paths) > 0 {
		h.onDrop(paths)
	}
}

func (h *WebViewHost) Eval(script string) {
	if h != nil && h.chromium != nil {
		h.chromium.Eval(script)
	}
}

func (h *WebViewHost) EvalDropPaths(paths []string) {
	b, err := json.Marshal(paths)
	if err != nil {
		return
	}
	h.Eval("window.__koifindOnFileDrop && window.__koifindOnFileDrop(" + string(b) + ");")
}

func (h *WebViewHost) SetTransparentBackground(transparent bool, r, g, b uint8) {
	if h == nil || h.chromium == nil {
		return
	}
	if transparent {
		h.chromium.SetBackgroundColour(0, 0, 0, 0)
		return
	}
	h.chromium.SetBackgroundColour(r, g, b, 255)
}

func (h *WebViewHost) Resize() {
	if h != nil && h.chromium != nil {
		h.chromium.Resize()
	}
}

func (h *WebViewHost) Focus() {
	if h != nil && h.chromium != nil {
		h.chromium.Focus()
	}
}

func (h *WebViewHost) NotifyParentPositionChanged() {
	if h != nil && h.chromium != nil {
		_ = h.chromium.NotifyParentWindowPositionChanged()
	}
}

func (h *WebViewHost) Shutdown() {
	if h != nil && h.chromium != nil {
		h.chromium.ShuttingDown()
	}
}
