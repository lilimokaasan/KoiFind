//go:build windows

package updater

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
	"koifind/internal/logging"
)

// CleanupOldBinary removes leftover .old and staging files created by a previous self-update.
func CleanupOldBinary() {
	exePath, err := os.Executable()
	if err != nil {
		return
	}
	oldPath := exePath + ".old"
	for i := 0; i < 5; i++ {
		if err := os.Remove(oldPath); err == nil || os.IsNotExist(err) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	tmpPath := filepath.Join(filepath.Dir(exePath), "KoiFind.exe.update.tmp")
	_ = os.Remove(tmpPath)
}

func moveFileReplace(from, to string, writeThrough bool) error {
	fromPtr, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	toPtr, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	flags := uint32(windows.MOVEFILE_REPLACE_EXISTING)
	if writeThrough {
		flags |= windows.MOVEFILE_WRITE_THROUGH
	}
	return windows.MoveFileEx(fromPtr, toPtr, flags)
}

// ApplyAndRestart atomically swaps the running executable with the verified downloaded binary and restarts KoiFind.
func (m *Manager) ApplyAndRestart(startHidden bool) error {
	m.mu.RLock()
	downloaded := m.status.DownloadedPath
	onBefore := m.onBeforeRestart
	onQuit := m.onQuit
	m.mu.RUnlock()

	if downloaded == "" {
		return errors.New("no downloaded update ready to apply")
	}
	if _, err := os.Stat(downloaded); err != nil {
		return fmt.Errorf("downloaded update missing: %w", err)
	}

	exePath, err := m.targetExePath()
	if err != nil {
		return err
	}

	m.setStatus(func(s *Status) {
		s.Phase = "applying"
		s.Error = ""
	})

	oldPath := exePath + ".old"
	_ = os.Remove(oldPath)

	if err := moveFileReplace(exePath, oldPath, false); err != nil {
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = fmt.Sprintf("Cannot replace running binary: %v", err)
		})
		return err
	}

	if err := moveFileReplace(downloaded, exePath, true); err != nil {
		// Roll back immediately so the user never ends up without KoiFind.exe.
		_ = moveFileReplace(oldPath, exePath, true)
		m.setStatus(func(s *Status) {
			s.Phase = "error"
			s.Error = fmt.Sprintf("Failed to install update (rolled back): %v", err)
		})
		return err
	}

	logging.Info("Swapped binary successfully; restarting %s", exePath)
	if onBefore != nil {
		onBefore()
	}

	args := []string{"--after-update"}
	if startHidden {
		args = append(args, "--start-hidden")
	}
	cmd := exec.Command(exePath, args...)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		logging.Error("Failed to launch updated KoiFind: %v", err)
		return err
	}

	if onQuit != nil {
		go onQuit()
	}
	time.AfterFunc(1500*time.Millisecond, func() {
		os.Exit(0)
	})
	return nil
}
