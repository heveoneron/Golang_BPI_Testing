package logger

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const maxLogFileSize int64 = 10 * 1024 * 1024 // 10 MB per file before rotating to .1

var (
	mu           sync.Mutex
	activeDir    string
	appFile      *os.File
	errFile      *os.File
	schedFile    *os.File
	initialized  bool
	stdoutTarget io.Writer = os.Stdout
)

// Init configures standard log output to mirror stdout into rotating files inside logDir:
//   - app.log: all application logs
//   - error.log: ERROR/WARN/FATAL and failure messages
//   - scheduler.log: worker/scheduler ticks and pull/push/sync logs
func Init(logDir string) error {
	dir := strings.TrimSpace(logDir)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("LOG_DIR"))
	}
	if dir == "" {
		dir = "logs"
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create log dir %s: %w", dir, err)
	}

	openLog := func(name string) (*os.File, error) {
		return os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	}

	af, err := openLog("app.log")
	if err != nil {
		return err
	}
	ef, err := openLog("error.log")
	if err != nil {
		_ = af.Close()
		return err
	}
	sf, err := openLog("scheduler.log")
	if err != nil {
		_ = af.Close()
		_ = ef.Close()
		return err
	}

	mu.Lock()
	closeFilesLocked()
	activeDir = dir
	appFile = af
	errFile = ef
	schedFile = sf
	initialized = true
	w := &routingWriter{}
	mu.Unlock()

	log.SetOutput(w)
	log.SetFlags(log.Ldate | log.Ltime | log.Lmicroseconds)
	return nil
}

// Writer returns an io.Writer that routes writes to stdout and initialized log files.
func Writer() io.Writer {
	return &routingWriter{}
}

// Dir returns the active log directory path.
func Dir() string {
	mu.Lock()
	defer mu.Unlock()
	if activeDir != "" {
		return activeDir
	}
	if d := strings.TrimSpace(os.Getenv("LOG_DIR")); d != "" {
		return d
	}
	return "logs"
}

// Close closes open log file handles (useful in tests and graceful shutdown).
func Close() {
	mu.Lock()
	defer mu.Unlock()
	closeFilesLocked()
	initialized = false
	log.SetOutput(os.Stdout)
}

func closeFilesLocked() {
	for _, f := range []*os.File{appFile, errFile, schedFile} {
		if f != nil {
			_ = f.Close()
		}
	}
	appFile, errFile, schedFile = nil, nil, nil
}

type routingWriter struct{}

func (w *routingWriter) Write(p []byte) (int, error) {
	mu.Lock()
	defer mu.Unlock()

	_, _ = stdoutTarget.Write(p)
	if !initialized {
		return len(p), nil
	}

	writeRotatedLocked(&appFile, "app.log", p)

	lower := strings.ToLower(string(p))
	isErr := isErrorLine(lower)
	isSched := isSchedulerLine(lower)

	if isErr {
		writeRotatedLocked(&errFile, "error.log", p)
	}
	if isSched || isErr {
		writeRotatedLocked(&schedFile, "scheduler.log", p)
	}
	return len(p), nil
}

func writeRotatedLocked(f **os.File, filename string, p []byte) {
	if *f == nil {
		return
	}
	if info, err := (*f).Stat(); err == nil && info.Size()+int64(len(p)) > maxLogFileSize {
		path := filepath.Join(activeDir, filename)
		_ = (*f).Close()
		_ = os.Remove(path + ".1")
		_ = os.Rename(path, path+".1")
		nf, openErr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if openErr != nil {
			*f = nil
			return
		}
		*f = nf
	}
	_, _ = (*f).Write(p)
}

func isErrorLine(lower string) bool {
	markers := []string{
		"[error]", "[warn]", "[fatal]", "panic:", "error:", " error ",
		"gagal", "failed", "connection refused", "i/o timeout", "context deadline exceeded",
		"503 ", "500 ", "401 ", "403 ",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

func isSchedulerLine(lower string) bool {
	markers := []string{
		"[worker", "auto-pull", "auto pull", "pull sql server", "pushdocuments",
		"syncall", "syncinventory", "maximo", "scheduler",
	}
	for _, m := range markers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// ReadTailLines returns up to maxLines trailing lines from the selected log file ("error", "scheduler", or "app").
func ReadTailLines(logType string, maxLines int) ([]string, string, error) {
	if maxLines <= 0 {
		maxLines = 200
	}
	if maxLines > 1000 {
		maxLines = 1000
	}

	filename := "error.log"
	switch strings.ToLower(strings.TrimSpace(logType)) {
	case "app", "all":
		filename = "app.log"
	case "scheduler", "worker":
		filename = "scheduler.log"
	case "", "error", "err":
		filename = "error.log"
	default:
		return nil, "", fmt.Errorf("unknown log type %q (allowed: error, scheduler, app)", logType)
	}

	path := filepath.Join(Dir(), filename)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, path, nil
		}
		return nil, path, err
	}

	trimmed := bytes.TrimRight(data, "\r\n")
	if len(trimmed) == 0 {
		return []string{}, path, nil
	}
	lines := strings.Split(strings.ReplaceAll(string(trimmed), "\r\n", "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines, path, nil
}
