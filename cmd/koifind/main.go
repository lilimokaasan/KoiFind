package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"koifind/internal/api"
	"koifind/internal/config"
	"koifind/internal/index"
	"koifind/internal/logging"
	"koifind/internal/search"
	"koifind/internal/updater"
	"koifind/internal/win32"
)

func resolveEffectiveTheme(theme string) string {
	if theme == "system" {
		if win32.IsSystemDarkTheme() {
			return "sakura-night"
		}
		return "sakura-light"
	}
	return theme
}

func main() {
	var (
		webOnly          = flag.Bool("web-only", false, "Run local HTTP API + UI without native Win32/WebView2 window")
		port             = flag.Int("port", 0, "HTTP port (0 = ephemeral)")
		debug            = flag.Bool("debug", false, "Enable DevTools and stderr logging")
		startHidden      = flag.Bool("start-hidden", false, "Start minimized to system tray")
		afterUpdate      = flag.Bool("after-update", false, "Wait briefly for previous instance exit after self-update")
		runService       = flag.Bool("service", false, "Run as Windows Service (KoiFindService)")
		installService   = flag.Bool("install-service", false, "Install and start KoiFindService (Administrator)")
		uninstallService = flag.Bool("uninstall-service", false, "Stop and remove KoiFindService (Administrator)")
	)
	flag.Parse()

	if *runService {
		if err := index.RunService(); err != nil {
			os.Exit(1)
		}
		return
	}
	if *installService {
		if err := index.InstallService(""); err != nil {
			fmt.Fprintf(os.Stderr, "InstallService failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if *uninstallService {
		if err := index.UninstallService(); err != nil {
			fmt.Fprintf(os.Stderr, "UninstallService failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	_ = logging.Init(*debug || *webOnly)
	defer logging.Close()

	updater.CleanupOldBinary()

	if *afterUpdate {
		time.Sleep(450 * time.Millisecond)
	}

	var releaseGuardOnce sync.Once
	var guard *win32.SingleInstanceGuard
	releaseGuard := func() {
		releaseGuardOnce.Do(func() {
			if guard != nil {
				guard.Release()
			}
		})
	}

	if !*webOnly {
		var acquired bool
		var err error
		guard, acquired, err = win32.AcquireSingleInstance()
		if err != nil {
			logging.Warn("AcquireSingleInstance warning: %v", err)
		} else if !acquired {
			logging.Info("Existing KoiFind instance signaled to show; exiting duplicate process")
			return
		} else {
			defer releaseGuard()
		}
	}

	cfgPath, err := config.DefaultConfigPath()
	if err != nil {
		logging.Error("DefaultConfigPath error: %v", err)
		os.Exit(1)
	}
	cfgStore, err := config.LoadStore(cfgPath)
	if err != nil {
		logging.Error("LoadStore error: %v", err)
		os.Exit(1)
	}
	cfg := cfgStore.Get()

	cachePath, _ := index.DefaultCachePath()
	histPath, _ := search.DefaultHistoryPath()
	hist := search.LoadHistory(histPath)

	elevated := index.IsElevated()
	engine := index.NewEngine(cfg, cachePath, elevated)

	appCtx, cancelApp := context.WithCancel(context.Background())
	defer cancelApp()

	engine.Start(appCtx)

	var appWinPtr atomic.Pointer[win32.AppWindow]
	var hotkey *win32.GlobalHotkey

	shutdown := func() {
		logging.Info("KoiFind shutting down...")
		if hotkey != nil {
			hotkey.Stop()
		}
		cancelApp()
		_ = engine.FlushCache()
		_ = hist.Save()
		if aw := appWinPtr.Load(); aw != nil {
			aw.RunOnUI(func() {
				aw.Quit()
			})
		}
	}

	updMgr := updater.NewManager(updater.DefaultRepo, updater.Version)

	srv, err := api.NewServer(api.Options{
		Port:     *port,
		Assets:   uiAssetsFS(),
		CfgStore: cfgStore,
		Engine:   engine,
		History:  hist,
		Updater:  updMgr,
		AppCtx:   appCtx,
		OnConfig: func(prev, next config.Config) {
			engine.UpdateConfig(appCtx, prev, next)
			if hotkey != nil {
				hotkey.UpdateConfig(next.TriggerKey, next.DoubleTapMs, next.MaxHoldMs, next.FallbackHotkey)
			}
			if aw := appWinPtr.Load(); aw != nil {
				effTheme := resolveEffectiveTheme(next.Theme)
				acrylic := next.Backdrop == "acrylic"
				pinned := next.Pinned
				aw.RunOnUI(func() {
					aw.UpdateAppearance(acrylic, effTheme, pinned)
				})
			}
		},
		OnQuit: shutdown,
	})
	if err != nil {
		logging.Error("NewServer error: %v", err)
		os.Exit(1)
	}
	defer srv.Close()

	updMgr.SetLifecycleHooks(
		func() bool {
			aw := appWinPtr.Load()
			return aw == nil || !aw.IsVisible()
		},
		func() {
			if hotkey != nil {
				hotkey.Stop()
			}
			_ = engine.FlushCache()
			_ = hist.Save()
			releaseGuard()
		},
		shutdown,
	)
	updMgr.StartBackgroundLoop(appCtx, func() (bool, bool) {
		c := cfgStore.Get()
		return c.AutoCheckUpdates, c.AutoInstallUpdates
	})

	logging.Info("KoiFind %s listening on %s (elevated=%v)", updater.Version, srv.URL(), elevated)

	if *webOnly {
		fmt.Printf("KoiFind web UI available at %s\n", srv.URL())
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		<-sigCh
		shutdown()
		return
	}

	trayCallbacks := win32.TrayCallbacks{
		OnToggle: func() {
			if aw := appWinPtr.Load(); aw != nil {
				aw.Toggle()
			}
		},
		OnPaste: func() {
			if aw := appWinPtr.Load(); aw != nil {
				aw.ShowAndFocus()
				aw.EvalJS("document.getElementById('pasteBtn')?.click();")
			}
		},
		OnRebuild: func() {
			engine.Rebuild(appCtx, cfgStore.Get())
		},
		OnSettings: func() {
			if aw := appWinPtr.Load(); aw != nil {
				aw.ShowAndFocus()
				aw.EvalJS("document.getElementById('settingsBtn')?.click();")
			}
		},
		OnCheckUpdates: func() {
			if aw := appWinPtr.Load(); aw != nil {
				aw.ShowAndFocus()
				aw.EvalJS("window.__koifindOpenUpdates && window.__koifindOpenUpdates();")
			}
		},
		OnAutoStart: func(next bool) {
			c := cfgStore.Get()
			c.StartWithWindows = next
			_ = cfgStore.Save(c)
			_ = win32.SetAutoStart(next, "")
		},
		IsAutoStart: func() bool {
			return win32.IsAutoStartEnabled()
		},
		OnQuit: shutdown,
	}

	hotkey = win32.StartGlobalHotkey(
		cfg.TriggerKey,
		cfg.DoubleTapMs,
		cfg.MaxHoldMs,
		cfg.FallbackHotkey,
		func() {
			if aw := appWinPtr.Load(); aw != nil {
				aw.PostToggle()
			}
		},
	)
	hotkey.SetMouseDownHandler(func(x, y int32) {
		if aw := appWinPtr.Load(); aw != nil {
			aw.PostMouseDown(x, y)
		}
	})
	defer hotkey.Stop()

	winOpts := win32.WindowOptions{
		URL:         srv.URL() + "/",
		Debug:       *debug,
		StartHidden: *startHidden,
		Pinned:      cfg.Pinned,
		Acrylic:     cfg.Backdrop == "acrylic",
		Theme:       resolveEffectiveTheme(cfg.Theme),
		Tray:        trayCallbacks,
	}

	logging.Info("Starting Win32 + WebView2 window (startHidden=%v, acrylic=%v)", *startHidden, winOpts.Acrylic)
	if err := win32.RunWindow(winOpts, func(w *win32.AppWindow) {
		appWinPtr.Store(w)
		srv.SetWindow(w)
	}); err != nil {
		logging.Error("RunWindow failed: %v", err)
		os.Exit(1)
	}

	// Allow brief flush before exit.
	cancelApp()
	_ = engine.FlushCache()
	_ = hist.Save()
	time.Sleep(50 * time.Millisecond)
}
