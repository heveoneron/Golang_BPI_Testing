package logger

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitAndRouting_WritesErrorAndSchedulerLogs(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	defer Close()

	log.Println("[INFO] Normal startup info")
	log.Println("[WORKER-PULL] Tick checking mxout_inter_trans (0 record)")
	log.Println("[ERROR] Pull SQL Server error: connection refused")

	appBytes, err := os.ReadFile(filepath.Join(dir, "app.log"))
	if err != nil {
		t.Fatalf("read app.log: %v", err)
	}
	if !strings.Contains(string(appBytes), "Normal startup info") || !strings.Contains(string(appBytes), "connection refused") {
		t.Fatalf("app.log missing expected lines: %s", string(appBytes))
	}

	errLines, _, err := ReadTailLines("error", 50)
	if err != nil {
		t.Fatalf("ReadTailLines error: %v", err)
	}
	if len(errLines) != 1 || !strings.Contains(errLines[0], "connection refused") {
		t.Fatalf("expected only error line in error.log, got: %+v", errLines)
	}

	schedLines, _, err := ReadTailLines("scheduler", 50)
	if err != nil {
		t.Fatalf("ReadTailLines scheduler: %v", err)
	}
	if len(schedLines) != 2 {
		t.Fatalf("expected 2 scheduler/error lines in scheduler.log, got %d: %+v", len(schedLines), schedLines)
	}
}
