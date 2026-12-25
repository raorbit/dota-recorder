package enrich

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const (
	// DefaultBaseURL is OpenDota's public API.
	DefaultBaseURL = "https://api.opendota.com"

	connectTimeout = 5 * time.Second
	requestTimeout = 10 * time.Second

	// maxBodyBytes bounds a response read. A fully parsed match is a few hundred kilobytes.
	maxBodyBytes = 64 << 20
)

// fetchKind is how one fetch went. Only fetchReady carries a body; the other three all mean the row
// stays pending and is tried again.
type fetchKind int

const (
	// fetchReady is a 200 with a parsed body that has a duration.
	fetchReady fetchKind = iota
	// fetchNotReady is a 200 that OpenDota hasn't parsed yet: no duration.
	fetchNotReady
	// fetchMissing is a 404: OpenDota hasn't ingested the match yet.
	fetchMissing
	// fetchTransient is a network failure, a timeout, any other status or a body that won't decode.
	fetchTransient
)

func (k fetchKind) String() string {
	switch k {
	case fetchReady:
		return "ready"
	case fetchNotReady:
		return "not ready"
	case fetchMissing:
		return "missing"
	case fetchTransient:
		return "transient"
	}
	return "fetchKind(" + strconv.Itoa(int(k)) + ")"
}

type fetchResult struct {
	kind  fetchKind
	match *openDotaMatch
}

// openDotaMatch is the part of OpenDota's /matches/{id} response the enricher reads. Every field is a
// pointer so an unparsed match decodes to nils rather than zeros.
type openDotaMatch struct {
	MatchID    *int64            `json:"match_id"`
	RadiantWin *bool             `json:"radiant_win"`
	Duration   *int              `json:"duration"`
	StartTime  *int64            `json:"start_time"`
	LobbyType  *int              `json:"lobby_type"`
	GameMode   *int              `json:"game_mode"`
	Players    []*openDotaPlayer `json:"players"`
}

// isEventGame reports whether this is a seasonal event game, by the same rule as the library's Event
// category.
func (m *openDotaMatch) isEventGame() bool {
	return (m.LobbyType != nil && *m.LobbyType == 12) || (m.GameMode != nil && *m.GameMode == 19)
}

// openDotaPlayer is one scoreboard row.
type openDotaPlayer struct {
	AccountID  *int64 `json:"account_id"`
	PlayerSlot *int   `json:"player_slot"`
	HeroID     *int   `json:"hero_id"`
	Kills      *int   `json:"kills"`
	Deaths     *int   `json:"deaths"`
	Assists    *int   `json:"assists"`
	GoldPerMin *int   `json:"gold_per_min"`
	XpPerMin   *int   `json:"xp_per_min"`
	NetWorth   *int   `json:"net_worth"`
	LastHits   *int   `json:"last_hits"`
	RankTier   *int   `json:"rank_tier"`
}

// matchSource fetches and classifies a match. It never fails: every failure is fetchTransient.
type matchSource interface {
	fetch(ctx context.Context, dotaMatchID int64) fetchResult
}

// openDotaClient asks OpenDota for a match.
type openDotaClient struct {
	baseURL  string
	http     *http.Client
	settings *settings.Store
	timeout  time.Duration
	log      *slog.Logger
}

func newOpenDotaClient(baseURL string, client *http.Client, config *settings.Store, logger *slog.Logger) *openDotaClient {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if client == nil {
		client = defaultHTTPClient()
	}
	return &openDotaClient{
		baseURL:  strings.TrimRight(baseURL, "/"),
		http:     client,
		settings: config,
		timeout:  requestTimeout,
		log:      logger,
	}
}

// defaultHTTPClient connects within connectTimeout. The whole request is bounded per call instead.
func defaultHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext
	return &http.Client{Transport: transport}
}

func (c *openDotaClient) fetch(ctx context.Context, dotaMatchID int64) fetchResult {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(dotaMatchID), nil)
	if err != nil {
		c.log.Debug("enrich: building the OpenDota request failed", "dota_match", dotaMatchID, "err", stripURL(err))
		return fetchResult{kind: fetchTransient}
	}
	response, err := c.http.Do(request)
	if err != nil {
		// Never log the URL: it carries the API key.
		c.log.Debug("enrich: OpenDota fetch failed", "dota_match", dotaMatchID, "err", stripURL(err))
		return fetchResult{kind: fetchTransient}
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, maxBodyBytes))
	if err != nil {
		c.log.Debug("enrich: reading the OpenDota response failed", "dota_match", dotaMatchID, "err", stripURL(err))
		return fetchResult{kind: fetchTransient}
	}
	return c.classify(response.StatusCode, body)
}

// classify maps a status and body to a result.
func (c *openDotaClient) classify(status int, body []byte) fetchResult {
	if status == http.StatusNotFound {
		return fetchResult{kind: fetchMissing}
	}
	if status != http.StatusOK {
		c.log.Debug("enrich: OpenDota returned an unexpected status, treating it as transient", "status", status)
		return fetchResult{kind: fetchTransient}
	}
	var match *openDotaMatch
	if err := json.Unmarshal(body, &match); err != nil {
		// A 200 that won't decode is far more likely an OpenDota hiccup than a broken match.
		c.log.Debug("enrich: could not decode the OpenDota match, treating it as transient", "err", err)
		return fetchResult{kind: fetchTransient}
	}
	if match == nil || match.Duration == nil {
		return fetchResult{kind: fetchNotReady}
	}
	return fetchResult{kind: fetchReady, match: match}
}

func (c *openDotaClient) url(dotaMatchID int64) string {
	u := c.baseURL + "/api/matches/" + strconv.FormatInt(dotaMatchID, 10)
	if key := strings.TrimSpace(c.settings.Get().OpenDotaAPIKey); key != "" {
		// A user-typed key may hold characters a URL can't; a real key is URL-safe already.
		u += "?api_key=" + url.QueryEscape(key)
	}
	return u
}

// stripURL drops the request URL from a transport error, since it carries the API key.
func stripURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s: %w", urlErr.Op, urlErr.Err)
	}
	return err
}
