package store

import (
	"slices"
	"testing"
)

func TestVideoPathsInUseCoversMatchesClipsAndTheJournal(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertAdopted(t, s, "match", "pending", `C:\v\match.mp4`, false, 1_000)
	insertAdopted(t, s, "match", "pending", "", false, 1_000)
	insertClipWithStatus(t, s, match, `C:\v\clips\clip.mp4`, "ready")
	insertClipWithStatus(t, s, match, "", "pending")
	for id, path := range map[string]string{"journaled": `C:\v\journaled.mp4`, "pathless": ""} {
		if err := s.OpenSession(ctx, Session{
			SessionID: id, SurrogateID: "surrogate-" + id, State: "stopping", VideoPath: path,
			OpenedAt: 900, UpdatedAt: 1_000,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var paths []string
	if err := s.InTx(ctx, func(tx *Tx) error {
		var err error
		paths, err = tx.VideoPathsInUse(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	slices.Sort(paths)
	want := []string{`C:\v\clips\clip.mp4`, `C:\v\journaled.mp4`, `C:\v\match.mp4`}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
}
