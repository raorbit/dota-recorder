package legacy

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const gib = int64(1 << 30)

// drives is a stand-in for the drives' sizes, by folder; a folder it doesn't name doesn't answer.
func drives(sizes map[string]int64) func(string) (uint64, uint64, error) {
	return func(dir string) (uint64, uint64, error) {
		size, ok := sizes[dir]
		if !ok {
			return 0, 0, errors.New("the device is not ready")
		}
		return 0, uint64(size), nil
	}
}

// 0.1.x counts each drive's cap up to the drive's size, an archive drive that doesn't answer adds
// nothing, and a recording drive that doesn't answer adds its cap whole (RetentionSweeper.capBytes).
func TestThe01xBudgetCountsEachCapUpToItsDrivesSize(t *testing.T) {
	sizes := map[string]int64{`D:\Dota2Rec`: 931 * gib, `E:\archive`: 400 * gib, `F:\big`: 4000 * gib}
	locations := []settings.StorageLocation{
		{Path: `E:\archive`, CapGB: 500}, // a cap above its drive's size
		{Path: `F:\big`, CapGB: 300},
		{Path: `G:\unplugged`, CapGB: 200},
		{Path: `F:\big`, CapGB: 0}, // no cap, no budget
	}
	cases := map[string]struct {
		old  settings.Settings
		want Budget
	}{
		"a cap above the recording drive's size": {
			old:  settings.Settings{VideoDir: `D:\Dota2Rec`, RetentionCapGB: 2000, StorageLocations: locations},
			want: Budget{VideoDir: `D:\Dota2Rec`, ActiveBytes: 931 * gib, ArchiveBytes: 700 * gib, VideoDriveBytes: 931 * gib},
		},
		"a cap below it": {
			old:  settings.Settings{VideoDir: `D:\Dota2Rec`, RetentionCapGB: 80},
			want: Budget{VideoDir: `D:\Dota2Rec`, ActiveBytes: 80 * gib, VideoDriveBytes: 931 * gib},
		},
		"no cap": {
			old:  settings.Settings{VideoDir: `D:\Dota2Rec`},
			want: Budget{VideoDir: `D:\Dota2Rec`, ActiveBytes: 50 * gib, VideoDriveBytes: 931 * gib},
		},
		"a recording drive that doesn't answer": {
			old:  settings.Settings{VideoDir: `X:\gone`, RetentionCapGB: 2000},
			want: Budget{VideoDir: `X:\gone`, ActiveBytes: 2000 * gib},
		},
		"a cap too large to count in bytes": {
			old:  settings.Settings{VideoDir: `X:\gone`, RetentionCapGB: math.MaxInt, StorageLocations: locations[1:2]},
			want: Budget{VideoDir: `X:\gone`, ActiveBytes: math.MaxInt64, ArchiveBytes: 300 * gib},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := legacyBudget(&c.old, drives(sizes))

			if got != c.want {
				t.Fatalf("budget = %+v, want %+v", got, c.want)
			}
			if name == "a cap too large to count in bytes" && got.Bytes() != math.MaxInt64 {
				t.Errorf("the whole budget = %d, want it to stop at the largest size rather than wrap", got.Bytes())
			}
		})
	}
}

// What 0.1.x's sweeper counts is every file of either app in the merged library that is still there,
// at its size on disk.
func TestTheMergeBackCountsWhat01xsSweeperWillCount(t *testing.T) {
	s := newSoaked(t)
	files := map[string]int{
		filepath.Join(s.videoDir, "2026-11-10 20-00-00.mp4"): 3000, // this app's recording
		s.recordedClip: 200, // and a clip of it
		filepath.Join(s.old.archiveDir, "1-one.mp4"): 1000, // 0.1.x's, where it archived it
		filepath.Join(s.old.videoDir, "three.mp4"):   500,  // 0.1.x's, recorded during the soak
	}
	for path, size := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	result, err := MergeBack(ctx, s.mergeOptions())

	if err != nil {
		t.Fatal(err)
	}
	// The rows whose files aren't there, the archived lion's and the other clips, count nothing.
	if result.StoredBytes != 3000+200+1000+500 {
		t.Errorf("stored = %d bytes, want the 4700 of the files that are there", result.StoredBytes)
	}
}
