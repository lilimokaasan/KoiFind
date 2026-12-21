package logging

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"
)

const maxLogBytes = 5 * 1024 * 1024

var (
	mu          sync.Mutex
	logFile     *os.File
	logPath     string
	initialized bool
	stdLogger   = log.New(os.Stderr, "[KoiFind] ", log.LstdFlags|log.Lmicroseconds)
)

type safeMultiWriter struct {
	primary   io.Writer
	secondary io.Writer
}

func (m safeMultiWriter) Write(p []byte) (int, error) {
	n, err := m.primary.Write(p)
	if m.secondary != nil {
		_, _ = m.secondary.Write(p)
	}
	return n, err
}

// Init initializes the rotating UTF-8 logger under %LOCALAPPDATA%\KoiFind\koifind.log.
func Init(alsoStderr bool) error {
	mu.Lock()
	defer mu.Unlock()
	if initialized {
		return nil
	}

	dir, err := DataDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	logPath = filepath.Join(dir, "koifind.log")
	rotateIfNeededLocked()

	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	logFile = f

	var w io.Writer = f
	if alsoStderr {
		w = safeMultiWriter{primary: f, secondary: os.Stderr}
	}
	stdLogger = log.New(w, "", 0)
	initialized = true
	return nil
}

// DataDir returns %LOCALAPPDATA%\KoiFind (or fallback under UserConfigDir).
func DataDir() (string, error) {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return filepath.Join(base, "KoiFind"), nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "KoiFind"), nil
}

// LogPath returns the active log file path.
func LogPath() string {
	mu.Lock()
	defer mu.Unlock()
	return logPath
}

// Close flushes and closes the log file.
func Close() {
	mu.Lock()
	defer mu.Unlock()
	if logFile != nil {
		_ = logFile.Sync()
		_ = logFile.Close()
		logFile = nil
	}
	initialized = false
}

func rotateIfNeededLocked() {
	if logPath == "" {
		return
	}
	info, err := os.Stat(logPath)
	if err != nil || info.Size() < maxLogBytes {
		return
	}
	if logFile != nil {
		_ = logFile.Close()
		logFile = nil
	}
	backup := logPath + ".1"
	_ = os.Remove(backup)
	_ = os.Rename(logPath, backup)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		logFile = f
		stdLogger.SetOutput(f)
	}
}

func writeLine(level, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	line := fmt.Sprintf("%s [%s] %s", ts, level, msg)

	mu.Lock()
	defer mu.Unlock()
	if logFile != nil {
		rotateIfNeededLocked()
	}
	stdLogger.Println(line)
}

// Info logs an informational message.
func Info(format string, args ...any) {
	writeLine("INFO", format, args...)
}

// Warn logs a non-fatal warning.
func Warn(format string, args ...any) {
	writeLine("WARN", format, args...)
}

// Error logs an error message.
func Error(format string, args ...any) {
	writeLine("ERROR", format, args...)
}

// SafeGo runs fn in a goroutine with panic recovery so background tasks never crash the app.
func SafeGo(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				writeLine("PANIC", "goroutine %s recovered: %v\n%s", name, r, string(debug.Stack()))
			}
		}()
		fn()
	}()
}
