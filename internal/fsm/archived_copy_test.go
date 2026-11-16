package fsm

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// nonZeroBytes is size bytes of a recording, none of them zero.
func nonZeroBytes(size int) []byte {
	out := make([]byte, size)
	for i := range out {
		out[i] = byte(1 + i%251)
	}
	return out
}

// zeroedFrom is content as an older archiver's copy cut short at at holds it: CopyFileEx sized the copy
// to full length up front, so from there on it reads as zeros.
func zeroedFrom(content []byte, at int) []byte {
	return zeroedBetween(content, at, len(content))
}

// zeroedBetween is content with [from, to) read as zeros: a stretch a drive never got.
func zeroedBetween(content []byte, from, to int) []byte {
	out := append([]byte(nil), content...)
	clear(out[from:to])
	return out
}

// alteredBetween is content with other, non-zero bytes in [from, to).
func alteredBetween(content []byte, from, to int) []byte {
	out := append([]byte(nil), content...)
	for i := from; i < to; i++ {
		if out[i] == 0x7f {
			out[i] = 0x7e
		} else {
			out[i] = 0x7f
		}
	}
	return out
}

func writeContent(t *testing.T, path string, content []byte, modified int64) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	setModified(t, path, time.UnixMilli(modified))
	return path
}

func TestJudgeCopyReadsTheCopyAgainstItsOriginal(t *testing.T) {
	recording := nonZeroBytes(256 * 1024)
	crashed := zeroedFrom(recording, 180*1024) // an OS crash cut the recording short: it ends in zeros
	for name, tc := range map[string]struct {
		copy, original []byte
		want           copyVerdict
	}{
		"the same bytes":                      {recording, recording, copyWhole},
		"both empty":                          {[]byte{}, []byte{}, copyWhole},
		"cut short":                           {zeroedFrom(recording, 100*1024), recording, copyLacking},
		"cut short in its last 64 KiB":        {zeroedFrom(recording, len(recording)-10*1024), recording, copyLacking},
		"a hole every sample reads":           {zeroedBetween(recording, 96*1024, 160*1024), recording, copyLacking},
		"a hole none of the samples reads":    {zeroedBetween(recording, 70*1024, 80*1024), recording, copyLacking},
		"a recording that ends in zeros":      {crashed, crashed, copyWhole},
		"cut between the samples of one":      {zeroedFrom(crashed, 170*1024), crashed, copyLacking},
		"other bytes where the copy has data": {recording, alteredBetween(recording, 120*1024, 136*1024), copyDifferent},
		"other bytes the samples miss":        {recording, alteredBetween(recording, 70*1024, 80*1024), copyDifferent},
		"an original that reads as zeros":     {recording, zeroedBetween(recording, 96*1024, 160*1024), copyDifferent},
		"an original cut short":               {recording, zeroedFrom(recording, 100*1024), copyDifferent},
		"another size":                        {recording, recording[:len(recording)-1], copyDifferent},
		"more than a megabyte, cut late":      {zeroedFrom(nonZeroBytes(3*1024*1024+5), 2*1024*1024+7), nonZeroBytes(3*1024*1024 + 5), copyLacking},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			copyPath := writeContent(t, filepath.Join(dir, "copy.mp4"), tc.copy, longAgo())
			originalPath := writeContent(t, filepath.Join(dir, "original.mp4"), tc.original, longAgo())
			if got := judgeCopy(copyPath, originalPath); got != tc.want {
				t.Fatalf("judgeCopy = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestJudgeCopyTakesAFileThatCannotBeReadAsUnreadable(t *testing.T) {
	dir := t.TempDir()
	present := writeContent(t, filepath.Join(dir, "present.mp4"), nonZeroBytes(1024), longAgo())
	missing := filepath.Join(dir, "unplugged", "missing.mp4")
	if got := judgeCopy(missing, present); got != copyUnreadable {
		t.Errorf("a missing copy = %v, want %v", got, copyUnreadable)
	}
	if got := judgeCopy(present, missing); got != copyUnreadable {
		t.Errorf("a missing original = %v, want %v", got, copyUnreadable)
	}
}
