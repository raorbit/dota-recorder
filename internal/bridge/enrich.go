package bridge

import (
	"context"
	"errors"
	"net/http"

	"github.com/raorbit/dota-recorder-go/internal/enrich"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// Requeuer puts a match back in line for its OpenDota lookup.
type Requeuer interface {
	Requeue(ctx context.Context, matchRowID int64) error
}

func (s *Server) registerEnrichRoutes() {
	s.route("POST /matches/{id}/enrich", s.retryEnrichment)
}

// retryEnrichment is the way out for a match the enricher gave up on: an OpenDota outage that
// outlasted the retries used to strand it in Unsorted for good. It answers with the row, pending
// again, and the outcome follows as a match.enriched or match.enrichFailed frame.
func (s *Server) retryEnrichment(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	err = s.enricher.Requeue(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return notFound("No match %d", id)
	case errors.Is(err, enrich.ErrAlreadyEnriched):
		return &apiError{status: http.StatusConflict, message: "This match already has its details."}
	case errors.Is(err, enrich.ErrNoDotaMatchID):
		return badRequest("This recording has no Dota match id, so there is nothing to look up.")
	case err != nil:
		return err
	}
	match, err := s.findMatch(r.Context(), id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, toMatchJSON(match))
}
