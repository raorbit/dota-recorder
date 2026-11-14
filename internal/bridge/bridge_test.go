package bridge

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	testToken  = "test-token"
	testOrigin = "http://wails.localhost"
)

func newServer(t *testing.T) *Server {
	t.Helper()
	return newFixture(t).server
}

func request(t *testing.T, s *Server, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func TestNewRefusesAnEmptyToken(t *testing.T) {
	_, err := New(Options{Logger: slog.Default()})
	if err == nil {
		t.Fatal("New with no token succeeded; the bridge must not run unauthenticated")
	}
	newFixture(t, func(opts *Options) {
		opts.Token = ""
		if _, err := New(*opts); err == nil {
			t.Fatal("New with everything but a token succeeded")
		}
		opts.Token = testToken
	})
}

func TestNewRefusesAMissingPart(t *testing.T) {
	cases := map[string]func(*Options){
		"store":       func(opts *Options) { opts.Store = nil },
		"settings":    func(opts *Options) { opts.Settings = nil },
		"maintenance": func(opts *Options) { opts.Maintenance = nil },
		"hub":         func(opts *Options) { opts.Hub = nil },
		"recorder":    func(opts *Options) { opts.Recorder = nil },
		"clip cutter": func(opts *Options) { opts.Clips = nil },
		"enricher":    func(opts *Options) { opts.Enricher = nil },
		"gsi setup":   func(opts *Options) { opts.Setup = nil },
	}
	for name, remove := range cases {
		t.Run(name, func(t *testing.T) {
			newFixture(t, func(opts *Options) {
				broken := *opts
				remove(&broken)
				if _, err := New(broken); err == nil {
					t.Fatalf("New without the %s succeeded; a route would panic on first use", name)
				}
			})
		})
	}
}

func TestNewAllowsNoOBS(t *testing.T) {
	// A dry run has no OBS to apply settings to.
	newFixture(t, func(opts *Options) { opts.OBS = nil })
}

func TestNewTokenIs256BitsAndUnique(t *testing.T) {
	first, err := NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	second, err := NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	if len(first) != 64 {
		t.Fatalf("token length = %d hex chars, want 64", len(first))
	}
	if first == second {
		t.Fatal("two tokens were identical")
	}
}

func TestHealthRequiresTheToken(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		headers map[string]string
		want    int
	}{
		{"no token", "/health", nil, http.StatusUnauthorized},
		{"wrong header", "/health", map[string]string{TokenHeader: "nope"}, http.StatusUnauthorized},
		{"wrong query", "/health?token=nope", nil, http.StatusUnauthorized},
		{"right header", "/health", map[string]string{TokenHeader: testToken}, http.StatusOK},
		{"right query", "/health?token=" + testToken, nil, http.StatusOK},
		{
			"a wrong header is not rescued by a right query",
			"/health?token=" + testToken,
			map[string]string{TokenHeader: "nope"},
			http.StatusUnauthorized,
		},
	}
	s := newServer(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := request(t, s, http.MethodGet, tc.target, tc.headers).Code; got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHealthBodyMatchesTheRendererContract(t *testing.T) {
	rec := request(t, newServer(t), http.MethodGet, "/health", map[string]string{TokenHeader: testToken})

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v (%q)", err, rec.Body.String())
	}
	want := map[string]any{"status": "ok", "version": "1.2.3", "dbReady": true, "schemaVersion": float64(store.LatestVersion)}
	if len(body) != len(want) {
		t.Fatalf("body = %v, want %v", body, want)
	}
	for key, value := range want {
		if body[key] != value {
			t.Fatalf("%s = %v, want %v", key, body[key], value)
		}
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
}

func TestDisallowedOriginIsRefusedEvenWithTheToken(t *testing.T) {
	rec := request(t, newServer(t), http.MethodGet, "/health", map[string]string{
		"Origin":    "https://evil.example",
		TokenHeader: testToken,
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("a disallowed origin got Access-Control-Allow-Origin: %q", got)
	}
}

func TestADisallowedOriginCannotFloodTheLog(t *testing.T) {
	// Any page in the user's browser can send this in a loop, with no token.
	hugePath := "/" + strings.Repeat("a", 1<<20)
	headers := map[string]string{"Origin": "https://evil.example/" + strings.Repeat("b", 1<<16)}
	logged := func(level slog.Level) string {
		var buffer bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buffer, &slog.HandlerOptions{Level: level}))
		s := newFixture(t, func(o *Options) { o.Logger = logger }).server
		if rec := request(t, s, http.MethodPost, hugePath, headers); rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
		}
		return buffer.String()
	}

	// The app logs at info, where a refusal writes nothing.
	if got := logged(slog.LevelInfo); got != "" {
		t.Fatalf("at info level the refusal logged %d bytes", len(got))
	}
	got := logged(slog.LevelDebug)
	if !strings.Contains(got, "disallowed origin") || len(got) > 1024 {
		t.Fatalf("at debug level the refusal logged %d bytes: %.300q", len(got), got)
	}
}

func TestAllowedOriginGetsCORSHeaders(t *testing.T) {
	rec := request(t, newServer(t), http.MethodGet, "/health", map[string]string{
		"Origin":    testOrigin,
		TokenHeader: testToken,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != testOrigin {
		t.Fatalf("Access-Control-Allow-Origin = %q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Origin" {
		t.Fatalf("Vary = %q", got)
	}
}

func TestAllowedOriginStillNeedsTheToken(t *testing.T) {
	rec := request(t, newServer(t), http.MethodGet, "/health", map[string]string{"Origin": testOrigin})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestPreflightFromAnAllowedOriginNeedsNoToken(t *testing.T) {
	rec := request(t, newServer(t), http.MethodOptions, "/health", map[string]string{
		"Origin":                        testOrigin,
		"Access-Control-Request-Method": http.MethodGet,
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if got := rec.Header().Get("Access-Control-Allow-Headers"); got != "Accept, Content-Type, "+TokenHeader {
		t.Fatalf("Access-Control-Allow-Headers = %q", got)
	}
}

func TestPreflightFromADisallowedOriginIsRefused(t *testing.T) {
	rec := request(t, newServer(t), http.MethodOptions, "/health", map[string]string{"Origin": "https://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
}

func TestOptionsWithoutAnOriginIsNotTreatedAsAPreflight(t *testing.T) {
	if got := request(t, newServer(t), http.MethodOptions, "/health", nil).Code; got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", got, http.StatusUnauthorized)
	}
}

func TestUnknownRouteIsHiddenBehindTheToken(t *testing.T) {
	s := newServer(t)
	if got := request(t, s, http.MethodGet, "/nope", nil).Code; got != http.StatusUnauthorized {
		t.Fatalf("without the token: status = %d, want %d", got, http.StatusUnauthorized)
	}
	if got := request(t, s, http.MethodGet, "/nope", map[string]string{TokenHeader: testToken}).Code; got != http.StatusNotFound {
		t.Fatalf("with the token: status = %d, want %d", got, http.StatusNotFound)
	}
}
