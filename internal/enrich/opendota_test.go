package enrich

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// roundTripFunc lets a test answer a request without any socket.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func clientFor(h *harness, baseURL string, client *http.Client) *openDotaClient {
	return newOpenDotaClient(baseURL, client, h.settings, quietLog())
}

// fakeOpenDota serves a canned answer and remembers what it was asked.
type fakeOpenDota struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newFakeOpenDota(t *testing.T, status int, body []byte) *fakeOpenDota {
	t.Helper()
	f := &fakeOpenDota{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.URL.RequestURI())
		f.mu.Unlock()
		w.WriteHeader(status)
		w.Write(body)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOpenDota) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func TestAFullBodyParsesAsReady(t *testing.T) {
	h := newHarness(t)
	result := clientFor(h, "", nil).classify(200, fixture(t, "match_response.json"))

	if result.kind != fetchReady {
		t.Fatalf("kind = %v, want ready", result.kind)
	}
	m := result.match
	if *m.MatchID != 7654321098 || !*m.RadiantWin || *m.Duration != 2415 || *m.LobbyType != 7 || *m.GameMode != 22 {
		t.Fatalf("match = %+v", m)
	}
	if len(m.Players) != 3 {
		t.Fatalf("players = %d, want 3", len(m.Players))
	}
	me := m.Players[0]
	if *me.AccountID != 96828122 || *me.PlayerSlot != 0 || *me.GoldPerMin != 412 || *me.XpPerMin != 533 ||
		*me.NetWorth != 18240 || *me.LastHits != 121 || *me.RankTier != 74 {
		t.Fatalf("player = %+v", me)
	}
}

func TestUnknownJSONKeysAreIgnored(t *testing.T) {
	h := newHarness(t)
	body := `{"match_id":42,"duration":100,"radiant_win":false,"barracks_status_dire":63,"players":[]}`

	if got := clientFor(h, "", nil).classify(200, []byte(body)).kind; got != fetchReady {
		t.Fatalf("kind = %v, want ready", got)
	}
}

func TestA200WithoutADurationIsNotReady(t *testing.T) {
	h := newHarness(t)

	if got := clientFor(h, "", nil).classify(200, fixture(t, "match_response_unparsed.json")).kind; got != fetchNotReady {
		t.Fatalf("kind = %v, want not ready", got)
	}
}

func TestA404IsMissing(t *testing.T) {
	h := newHarness(t)

	if got := clientFor(h, "", nil).classify(404, nil).kind; got != fetchMissing {
		t.Fatalf("kind = %v, want missing", got)
	}
}

func TestA500IsTransient(t *testing.T) {
	h := newHarness(t)

	if got := clientFor(h, "", nil).classify(500, []byte("oops")).kind; got != fetchTransient {
		t.Fatalf("kind = %v, want transient", got)
	}
}

func TestA200ThatWontDecodeIsTransientNotAFailure(t *testing.T) {
	h := newHarness(t)

	if got := clientFor(h, "", nil).classify(200, []byte("not json at all")).kind; got != fetchTransient {
		t.Fatalf("kind = %v, want transient", got)
	}
}

func TestATransportErrorIsTransientAndNeverLogsTheKey(t *testing.T) {
	h := newHarness(t)
	if err := h.settings.Update(func(s *settings.Settings) { s.OpenDotaAPIKey = "secret-key-123" }); err != nil {
		t.Fatal(err)
	}
	failing := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("boom")
	})}
	logs := &syncBuffer{}
	client := newOpenDotaClient("http://opendota.invalid", failing, h.settings, debugLog(logs))

	if got := client.fetch(ctx, 123).kind; got != fetchTransient {
		t.Fatalf("kind = %v, want transient", got)
	}
	if !strings.Contains(logs.String(), "boom") {
		t.Fatalf("the failure was not logged: %s", logs)
	}
	if strings.Contains(logs.String(), "secret-key-123") {
		t.Fatalf("the API key leaked into the log: %s", logs)
	}
}

func TestA200BodyDrivesAFetchEndToEnd(t *testing.T) {
	h := newHarness(t)
	server := newFakeOpenDota(t, 200, fixture(t, "match_response.json"))

	if got := clientFor(h, server.URL, server.Client()).fetch(ctx, 7654321098).kind; got != fetchReady {
		t.Fatalf("kind = %v, want ready", got)
	}
	if got := server.requests(); len(got) != 1 || got[0] != "/api/matches/7654321098" {
		t.Fatalf("requests = %v", got)
	}
}

func TestA404FromTheServerIsMissing(t *testing.T) {
	h := newHarness(t)
	server := newFakeOpenDota(t, 404, []byte(`{"error":"Not Found"}`))

	if got := clientFor(h, server.URL, server.Client()).fetch(ctx, 1).kind; got != fetchMissing {
		t.Fatalf("kind = %v, want missing", got)
	}
}

func TestTheAPIKeyIsEscapedInTheRequest(t *testing.T) {
	h := newHarness(t)
	if err := h.settings.Update(func(s *settings.Settings) { s.OpenDotaAPIKey = " ab cd#ef " }); err != nil {
		t.Fatal(err)
	}
	server := newFakeOpenDota(t, 200, fixture(t, "match_response.json"))

	clientFor(h, server.URL, server.Client()).fetch(ctx, 7654321098)

	got := server.requests()
	if len(got) != 1 || got[0] != "/api/matches/7654321098?api_key=ab+cd%23ef" {
		t.Fatalf("requests = %v", got)
	}
}

func TestABlankAPIKeySendsNoQuery(t *testing.T) {
	h := newHarness(t)
	server := newFakeOpenDota(t, 200, fixture(t, "match_response.json"))

	clientFor(h, server.URL+"/", server.Client()).fetch(ctx, 42)

	if got := server.requests(); len(got) != 1 || got[0] != "/api/matches/42" {
		t.Fatalf("requests = %v", got)
	}
}

func TestASlowServerTimesOutAsTransient(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client := clientFor(h, server.URL, server.Client())
	client.timeout = 50 * time.Millisecond

	start := time.Now()
	if got := client.fetch(ctx, 1).kind; got != fetchTransient {
		t.Fatalf("kind = %v, want transient", got)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the fetch took %v, the timeout did not apply", elapsed)
	}
}

func TestTheEnricherUsesTheConfiguredServer(t *testing.T) {
	h := newHarness(t)
	server := newFakeOpenDota(t, 200, fixture(t, "match_response.json"))
	h.enricher.source = clientFor(h, server.URL, server.Client())
	id := h.insertPending(7654321098)

	h.enricher.ProcessDue(ctx)

	h.expectState(id, "enriched")
	if got := len(server.requests()); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}
