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

func TestACleanRunLeavesNoCrashToReport(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "log")

	for run := range 2 {
		file, lastCrash, err := OpenCrashFile(dir)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		file.Close()
		if lastCrash != "" {
			t.Fatalf("run %d reported a crash at %s", run, lastCrash)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, lastCrashFileName)); !os.IsNotExist(err) {
		t.Fatalf("a trace was kept with no crash: %v", err)
	}
}

func TestACrashIsReportedOnceAndKeptUntilTheNextOne(t *testing.T) {
	dir := t.TempDir()
	crashOnce := func(trace string) {
		t.Helper()
		file, _, err := OpenCrashFile(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(trace); err != nil {
			t.Fatal(err)
		}
		file.Close()
	}
	nextStart := func() string {
		t.Helper()
		file, lastCrash, err := OpenCrashFile(dir)
		if err != nil {
			t.Fatal(err)
		}
		file.Close()
		if raw, _ := os.ReadFile(filepath.Join(dir, crashFileName)); len(raw) != 0 {
			t.Fatalf("the new run's crash file isn't empty: %q", raw)
		}
		return lastCrash
	}

	crashOnce("fatal error: concurrent map writes")
	lastCrash := nextStart()
	if lastCrash != filepath.Join(dir, lastCrashFileName) {
		t.Fatalf("lastCrash = %q", lastCrash)
	}
	if raw, _ := os.ReadFile(lastCrash); string(raw) != "fatal error: concurrent map writes" {
		t.Fatalf("kept trace = %q", raw)
	}

	// The run after that one was clean: nothing more to report, and the trace is still there to read.
	if again := nextStart(); again != "" {
		t.Fatalf("the same crash was reported twice, at %s", again)
	}
	if raw, _ := os.ReadFile(lastCrash); string(raw) != "fatal error: concurrent map writes" {
		t.Fatalf("kept trace after a clean run = %q", raw)
	}

	// A later crash replaces it, so the folder never holds more than two traces.
	crashOnce("panic: second")
	nextStart()
	if raw, _ := os.ReadFile(lastCrash); string(raw) != "panic: second" {
		t.Fatalf("kept trace after a second crash = %q", raw)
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
