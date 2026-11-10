package bridge

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

func enrichRoute(id int64) string {
	return fmt.Sprintf("/matches/%d/enrich", id)
}

func TestRetryingAFailedMatchPutsItBackInLine(t *testing.T) {
	f := newFixture(t)
	id := f.insertMatch(store.NewMatch{DotaMatchID: ptr(int64(8912013386)), EnrichmentState: "failed", Hero: "npc_dota_hero_axe"})
	// As the enricher leaves a row it has given up on: attempts spent.
	if _, err := f.db.ApplyEnrichmentRetry(context.Background(), id, "failed", 10, nil); err != nil {
		t.Fatal(err)
	}

	rec := f.do(http.MethodPost, enrichRoute(id), nil)

	wantStatus(t, rec, http.StatusOK)
	if row := decode[matchJSON](t, rec); row.ID != id || row.EnrichmentState != "pending" {
		t.Fatalf("row = %+v, want match %d pending again", row, id)
	}
	progress, err := f.db.FindEnrichmentProgress(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if progress.State != "pending" || progress.Attempts != 0 || progress.NextAfterMs != nil {
		t.Fatalf("progress = %+v, want a fresh start that is due now", progress)
	}
}

func TestRetryingIsRefusedWhenThereIsNothingToRetry(t *testing.T) {
	f := newFixture(t)
	enriched := f.insertMatch(store.NewMatch{DotaMatchID: ptr(int64(1)), EnrichmentState: "enriched"})
	manual := f.insertMatch(store.NewMatch{RecordKind: "manual", EnrichmentState: "failed"})
	cases := []struct {
		name   string
		id     int64
		status int
	}{
		{"a match that already has its details", enriched, http.StatusConflict},
		{"a recording with no Dota match id", manual, http.StatusBadRequest},
		{"an unknown match", 999_999, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(http.MethodPost, enrichRoute(tc.id), nil)

			wantStatus(t, rec, tc.status)
			if failureMessage(t, rec) == "" {
				t.Fatal("the refusal has no message for the window to show")
			}
		})
	}
	// A refusal must leave the row as it was.
	if row, err := f.db.FindMatch(context.Background(), manual); err != nil || row.EnrichmentState != "failed" {
		t.Fatalf("row = %+v, err = %v", row, err)
	}
}
