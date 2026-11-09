package procs

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startSleeper runs a child that lives until it's killed, standing in for OBS. ping is available on
// every Windows machine and takes no input.
func startSleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("ping", "-n", "120", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the child: %v", err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd
}

func waitExit(t *testing.T, cmd *exec.Cmd, within time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(within):
		t.Fatalf("process %d did not exit within %v", cmd.Process.Pid, within)
		return nil
	}
}

// The reason the Job Object exists: if this process dies without running any cleanup, the OS reaps
// OBS, which would otherwise hold the websocket port and a capture lock and block the next launch.
func TestClosingTheJobKillsAssignedProcesses(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	child := startSleeper(t)

	if err := job.Assign(child.Process.Pid); err != nil {
		t.Fatalf("Assign: %v", err)
	}
	if err := job.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	waitExit(t, child, 10*time.Second)
}

func TestAProcessStaysAliveWhileTheJobIsOpen(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	defer job.Close()
	child := startSleeper(t)
	if err := job.Assign(child.Process.Pid); err != nil {
		t.Fatalf("Assign: %v", err)
	}

	time.Sleep(200 * time.Millisecond)

	if running, err := IsExecutableRunning(filepath.Base("PING.EXE")); err != nil || !running {
		t.Fatalf("running = %v, err = %v", running, err)
	}
}

func TestAssigningAProcessThatIsGoneReportsAnError(t *testing.T) {
	job, err := NewJob()
	if err != nil {
		t.Fatalf("NewJob: %v", err)
	}
	defer job.Close()

	if err := job.Assign(0x7ffffff0); err == nil {
		t.Fatal("expected an error for a pid that doesn't exist")
	}
}

func TestIsExecutableRunningFindsThisTestAndIgnoresCase(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Base(exe), strings.ToUpper(filepath.Base(exe))} {
		if running, err := IsExecutableRunning(name); err != nil || !running {
			t.Errorf("IsExecutableRunning(%q) = %v, %v", name, running, err)
		}
	}
}

func TestIsExecutableRunningIsFalseForAnUnknownName(t *testing.T) {
	name := fmt.Sprintf("no-such-program-%d.exe", os.Getpid())
	if running, err := IsExecutableRunning(name); err != nil || running {
		t.Fatalf("running = %v, err = %v", running, err)
	}
}

func copyOf(t *testing.T, source, target string) string {
	t.Helper()
	content, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, content, 0o755); err != nil {
		t.Fatal(err)
	}
	return target
}

func pingPath(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ping")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// Only the process running this exact executable may be touched, never another copy with the same
// name: the installed 0.1.x runs an obs64.exe of its own.
func TestKillByExecutableEndsOnlyTheProcessOfThatFile(t *testing.T) {
	dir := t.TempDir()
	ours := copyOf(t, pingPath(t), filepath.Join(dir, "sleeper-ours.exe"))
	otherDir := filepath.Join(dir, "other")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}
	theirs := copyOf(t, pingPath(t), filepath.Join(otherDir, "sleeper-ours.exe"))

	mine := exec.Command(ours, "-n", "120", "127.0.0.1")
	other := exec.Command(theirs, "-n", "120", "127.0.0.1")
	for _, cmd := range []*exec.Cmd{mine, other} {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cmd.Process.Kill()
			cmd.Wait()
		})
	}

	killed, err := KillByExecutable(ours, 5*time.Second)
	if err != nil {
		t.Fatalf("KillByExecutable: %v", err)
	}
	if killed != 1 {
		t.Fatalf("killed = %d, want 1", killed)
	}
	waitExit(t, mine, 10*time.Second)

	if err := other.Process.Signal(os.Signal(nil)); err != nil && strings.Contains(err.Error(), "finished") {
		t.Fatal("the other copy was killed")
	}
	if running, _ := IsExecutableRunning("sleeper-ours.exe"); !running {
		t.Fatal("the other copy should still be running")
	}
}

func TestKillByExecutableFindsNothingForAFileNotRunning(t *testing.T) {
	killed, err := KillByExecutable(filepath.Join(t.TempDir(), "not-running.exe"), time.Second)
	if err != nil {
		t.Fatalf("KillByExecutable: %v", err)
	}
	if killed != 0 {
		t.Fatalf("killed = %d, want 0", killed)
	}
}

func TestCanonicalIgnoresCaseAndDotSegments(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "obs64.exe")
	if err := os.WriteFile(exe, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	messy := strings.ToUpper(dir + `\sub\..\obs64.exe`)

	got, ok := Canonical(messy)
	want, wantOK := Canonical(exe)
	if !ok || !wantOK || got != want {
		t.Fatalf("Canonical(%q) = %q, want %q", messy, got, want)
	}
}

// %LOCALAPPDATA% moved to another drive behind a junction: the configured path and the path Windows
// reports for the running process must still compare equal.
func TestCanonicalSeesThroughAJunction(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real", "bin")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(real, "obs64.exe")
	if err := os.WriteFile(exe, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, filepath.Join(dir, "real")).CombinedOutput(); err != nil {
		t.Skipf("could not create a junction here: %v: %s", err, out)
	}
	defer exec.Command("cmd", "/c", "rmdir", link).Run()

	got, ok := Canonical(filepath.Join(link, "bin", "obs64.exe"))
	want, wantOK := Canonical(exe)
	if !ok || !wantOK || got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCanonicalOfAFileThatDoesNotExistFallsBackToTheLexicalForm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Missing.EXE")

	got, ok := Canonical(path)

	if !ok || got != strings.ToLower(path) {
		t.Fatalf("got %q, %v", got, ok)
	}
}

func TestCanonicalOfAnInvalidPathIsRejected(t *testing.T) {
	if got, ok := Canonical("C:/bad\x00path"); ok {
		t.Fatalf("got %q", got)
	}
}
