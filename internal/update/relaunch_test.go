package update

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTheRelaunchMarkerIsConsumedOnceWhileFresh(t *testing.T) {
	dir := t.TempDir()
	at := time.UnixMilli(1_000_000)
	WriteRelaunchHiddenMarker(dir, at)
	if !fileExists(filepath.Join(dir, RelaunchHiddenMarkerName)) {
		t.Fatal("no marker written")
	}
	if !ConsumeRelaunchHiddenMarker(dir, at.Add(20*time.Second)) {
		t.Fatal("a fresh marker was not honoured")
	}
	// Gone after the first read: the launch after next starts normally.
	if fileExists(filepath.Join(dir, RelaunchHiddenMarkerName)) {
		t.Fatal("the marker survived being consumed")
	}
	if ConsumeRelaunchHiddenMarker(dir, at.Add(30*time.Second)) {
		t.Fatal("the marker was honoured twice")
	}
}

func TestAStaleRelaunchMarkerIsIgnoredAndRemoved(t *testing.T) {
	dir := t.TempDir()
	at := time.UnixMilli(1_000_000)
	WriteRelaunchHiddenMarker(dir, at)
	if ConsumeRelaunchHiddenMarker(dir, at.Add(RelaunchMarkerMaxAge+time.Millisecond)) {
		t.Fatal("a stale marker was honoured")
	}
	if fileExists(filepath.Join(dir, RelaunchHiddenMarkerName)) {
		t.Fatal("the stale marker was left behind")
	}
}

func TestARelaunchMarkerFromTheFutureOrWithGarbageIsIgnored(t *testing.T) {
	dir := t.TempDir()
	WriteRelaunchHiddenMarker(dir, time.UnixMilli(2_000_000))
	if ConsumeRelaunchHiddenMarker(dir, time.UnixMilli(1_000_000)) {
		t.Fatal("a marker from the future was honoured")
	}
	if err := os.WriteFile(filepath.Join(dir, RelaunchHiddenMarkerName), []byte("soon"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ConsumeRelaunchHiddenMarker(dir, time.UnixMilli(1_000_000)) {
		t.Fatal("a garbage marker was honoured")
	}
}

func TestNoRelaunchMarkerIsTheDefaultAndClearToleratesThat(t *testing.T) {
	dir := t.TempDir()
	if ConsumeRelaunchHiddenMarker(dir, time.UnixMilli(1_000_000)) {
		t.Fatal("honoured a marker that was never written")
	}
	ClearRelaunchHiddenMarker(dir)
	ClearRelaunchHiddenMarker(filepath.Join(dir, "missing", "deeper"))
}

func TestWritingTheRelaunchMarkerCreatesItsDirectory(t *testing.T) {
	nested := filepath.Join(t.TempDir(), "a", "b")
	m := FileRelaunchMarker{Dir: nested, Now: func() time.Time { return time.UnixMilli(5) }}
	m.MarkHidden()
	if !ConsumeRelaunchHiddenMarker(nested, time.UnixMilli(10)) {
		t.Fatal("the marker was not written into a new directory")
	}
	m.MarkHidden()
	m.Clear()
	if fileExists(filepath.Join(nested, RelaunchHiddenMarkerName)) {
		t.Fatal("Clear left the marker")
	}
}
