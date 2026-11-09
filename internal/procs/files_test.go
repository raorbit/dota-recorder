package procs

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A delete that lands while a stream holds the file must succeed, or the row goes and the file stays.
func TestASharedFileCanBeDeletedWhileOpen(t *testing.T) {
	path := writeTemp(t, "a.mp4", "recording")

	file, err := OpenShared(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	if err := os.Remove(path); err != nil {
		t.Fatalf("deleting the open file failed: %v", err)
	}
	content, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("reading after the delete failed: %v", err)
	}
	if string(content) != "recording" {
		t.Fatalf("content = %q", content)
	}
}

func TestASharedFileCanBeRenamedWhileOpen(t *testing.T) {
	path := writeTemp(t, "a.mp4", "recording")
	file, err := OpenShared(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatalf("renaming the open file failed: %v", err)
	}
}

func TestOpeningAMissingFileFailsAsNotExist(t *testing.T) {
	_, err := OpenShared(filepath.Join(t.TempDir(), "gone.mp4"))
	if !os.IsNotExist(err) {
		t.Fatalf("err = %v, want not-exist", err)
	}
}

func TestDiskSpaceReadsARealDrive(t *testing.T) {
	free, total, err := DiskSpace(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || free > total {
		t.Fatalf("free = %d, total = %d", free, total)
	}
}

func TestDiskSpaceFailsForAFolderThatDoesNotExist(t *testing.T) {
	if _, _, err := DiskSpace(filepath.Join(t.TempDir(), "not-there")); err == nil {
		t.Fatal("no error for a missing folder")
	}
}

func TestRevealablePath(t *testing.T) {
	cases := []struct {
		name, in, want string
		ok             bool
	}{
		{"drive path", `C:\Users\me\Videos\m.mp4`, `C:\Users\me\Videos\m.mp4`, true},
		{"forward slashes", `C:/Users/me/m.mp4`, `C:/Users/me/m.mp4`, true},
		{"unc path", `\\nas\share\clips\m.mp4`, `\\nas\share\clips\m.mp4`, true},
		{"trims whitespace", `   C:\x\y.mp4   `, `C:\x\y.mp4`, true},
		{"dots inside a name", `C:\a\b..c\d.mp4`, `C:\a\b..c\d.mp4`, true},
		{"blank", "   ", "", false},
		{"relative", `foo\bar.mp4`, "", false},
		{"dot relative", `.\x.mp4`, "", false},
		{"forward relative", `clips/m.mp4`, "", false},
		{"traversal", `C:\a\..\b.mp4`, "", false},
		{"forward traversal", `C:/a/../b.mp4`, "", false},
		{"traversal at the root", `C:\..\Windows\system32`, "", false},
		{"a quote", `C:\a" /c calc.exe "`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RevealablePath(tc.in)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("RevealablePath(%q) = %q, %v", tc.in, got, ok)
			}
		})
	}
}

func TestThePathIsQuotedOnItsOwnAfterSelect(t *testing.T) {
	got := revealCommandLine(`C:/Users/me/My Videos/a b.mp4`)
	if want := `explorer.exe /select,"C:\Users\me\My Videos\a b.mp4"`; got != want {
		t.Fatalf("command line = %s", got)
	}
}

func TestPathIsAccessible(t *testing.T) {
	if path := writeTemp(t, "a.mp4", "x"); !PathIsAccessible(path) {
		t.Fatal("an existing file read as inaccessible")
	}
	if PathIsAccessible(filepath.Join(t.TempDir(), "gone.mp4")) {
		t.Fatal("a missing file read as accessible")
	}
}

// The guarantee: an unreachable share whose stat never returns can't hang the caller.
func TestAStatThatNeverReturnsTimesOutAsInaccessible(t *testing.T) {
	never := make(chan struct{})
	defer close(never)
	stat := func(string) (os.FileInfo, error) {
		<-never
		return nil, nil
	}

	started := time.Now()
	if existsWithin(stat, `\\offline\share\a.mp4`, 20*time.Millisecond) {
		t.Fatal("reported an unreachable path as accessible")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("took %v", elapsed)
	}
}

func TestRevealCommandLineKeepsAPathWithoutSpacesQuoted(t *testing.T) {
	if got := revealCommandLine(`D:\a.mp4`); !strings.HasSuffix(got, `/select,"D:\a.mp4"`) {
		t.Fatalf("command line = %s", got)
	}
}
