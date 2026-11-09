package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewWritesToTheLogFileAndCreatesItsDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "log")

	app, _, closer := New(dir)
	app.Info("hello from the test", "frames", 3)
	if err := closer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	line := readLog(t, dir)
	if !strings.Contains(line, "hello from the test") || !strings.Contains(line, "frames=3") {
		t.Fatalf("log line missing the message or its attribute: %q", line)
	}
}

func TestFrameworkLoggerKeepsOnlyWarningsAndUp(t *testing.T) {
	dir := t.TempDir()

	_, framework, closer := New(dir)
	framework.Info("served an asset")
	framework.Warn("something went wrong")
	if err := closer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	log := readLog(t, dir)
	if strings.Contains(log, "served an asset") {
		t.Fatalf("an info line got through: %q", log)
	}
	if !strings.Contains(log, "something went wrong") {
		t.Fatalf("the warning is missing: %q", log)
	}
}

func readLog(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	return string(raw)
}
