// Package bridge is the loopback API the window talks to: REST for the library, the settings and the
// recorder, and a WebSocket for live status.
//
// Binding to 127.0.0.1 keeps the LAN out but does not stop a web page open in the user's own browser
// from sending requests to 127.0.0.1, so that page is the threat the two checks here defend against:
//
//   - The per-launch token is the real gate. A caller without it gets 401 on everything except a
//     CORS preflight, which carries no data and which a browser never attaches the token to.
//   - The origin allow-list is defense in depth: a browser request from any other site gets 403 and
//     no CORS headers, so it can't read a response even if the token ever leaked.
//
// A hostile process running as the same user is out of scope: it could read the database directly.
package bridge

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"unicode/utf8"

	"github.com/raorbit/dota-recorder-go/internal/obs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// TokenHeader carries the token on REST calls.
const TokenHeader = "X-Dotarec-Token"

// tokenParam carries the token where a header can't be set: the WebSocket handshake and <video> or
// <img> sources.
const tokenParam = "token"

// maxLoggedRequestBytes bounds how much of a refused request's origin or path reaches the log. Both
// are whatever the sender chose, and the sender may be any page open in the user's browser.
const maxLoggedRequestBytes = 200

// DefaultOrigins are the two origins the Wails window can have on Windows: the embedded build, and
// `task dev`, where Wails keeps the same host but adds the Vite dev server's port.
var DefaultOrigins = []string{"http://wails.localhost", "http://wails.localhost:5173"}

// SettingsStore is where settings live. It's an interface so a test can see what happens inside an
// update.
type SettingsStore interface {
	Get() *settings.Settings
	Try(mutate func(*settings.Settings) error) error
}

// OBS is what the settings pages reach of OBS: saved settings are applied to it, and the scene
// preview and the audio pickers are read from it.
type OBS interface {
	ReconcileAudioOnDemand()
	ApplyProfile() error
	// ScenePreview returns a data URI of the scene, blank when OBS has no frame to give.
	ScenePreview() string
	AudioInputs(kind string) ([]obs.AudioInputOption, error)
}

// Options configures a Server.
type Options struct {
	// Token is the per-launch secret from NewToken. It is required: there is no unauthenticated mode.
	Token string
	// Version is reported by /health.
	Version string
	// Origins are the browser origins allowed to call the bridge.
	Origins []string
	Logger  *slog.Logger

	Store    *store.Store
	Settings SettingsStore
	// Maintenance serializes everything that moves or deletes recordings.
	Maintenance sync.Locker
	Hub         *Hub
	// Deletes runs the library's deletes under Maintenance. Nil gets a queue of the Server's own; the
	// app passes the one its status lists and its quit drains.
	Deletes  *DeleteQueue
	Recorder Recorder
	// Clips cuts clips, and Enricher retries a match's OpenDota lookup.
	Clips    ClipCutter
	Enricher Requeuer
	// Setup installs the GSI cfg into Dota.
	Setup GSISetup
	// OBS is nil in a dry run.
	OBS OBS
}

// Server is the bridge's http.Handler.
type Server struct {
	token       []byte
	version     string
	origins     map[string]struct{}
	log         *slog.Logger
	mux         *http.ServeMux
	store       *store.Store
	settings    SettingsStore
	maintenance sync.Locker
	hub         *Hub
	deletes     *DeleteQueue
	recorder    Recorder
	clips       ClipCutter
	enricher    Requeuer
	setup       GSISetup
	obs         OBS
}

// NewToken returns a fresh 256-bit token as hex.
func NewToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// New builds a Server. An empty token is an error rather than an open API.
func New(opts Options) (*Server, error) {
	if opts.Token == "" {
		return nil, errors.New("bridge: a token is required")
	}
	// Named here rather than left to panic inside the first request that needs one.
	switch {
	case opts.Store == nil:
		return nil, errors.New("bridge: a store is required")
	case opts.Settings == nil:
		return nil, errors.New("bridge: settings are required")
	case opts.Maintenance == nil:
		return nil, errors.New("bridge: a maintenance lock is required")
	case opts.Hub == nil:
		return nil, errors.New("bridge: a hub is required")
	case opts.Recorder == nil:
		return nil, errors.New("bridge: a recorder is required")
	case opts.Clips == nil:
		return nil, errors.New("bridge: a clip cutter is required")
	case opts.Enricher == nil:
		return nil, errors.New("bridge: an enricher is required")
	case opts.Setup == nil:
		return nil, errors.New("bridge: the GSI setup is required")
	}
	deletes := opts.Deletes
	if deletes == nil {
		deletes = NewDeleteQueue(opts.Maintenance, opts.Hub, opts.Logger)
	}
	origins := make(map[string]struct{}, len(opts.Origins))
	for _, origin := range opts.Origins {
		origins[origin] = struct{}{}
	}
	s := &Server{
		token:       []byte(opts.Token),
		version:     opts.Version,
		origins:     origins,
		log:         opts.Logger,
		mux:         http.NewServeMux(),
		store:       opts.Store,
		settings:    opts.Settings,
		maintenance: opts.Maintenance,
		hub:         opts.Hub,
		deletes:     deletes,
		recorder:    opts.Recorder,
		clips:       opts.Clips,
		enricher:    opts.Enricher,
		setup:       opts.Setup,
		obs:         opts.OBS,
	}
	s.route("GET /health", s.handleHealth)
	s.registerMatchRoutes()
	s.registerClipRoutes()
	s.registerEnrichRoutes()
	s.registerSettingsRoutes()
	s.registerStorageRoutes()
	s.registerStatusRoutes()
	s.registerOBSRoutes()
	s.registerSetupRoutes()
	return s, nil
}

// ServeHTTP applies the origin check, answers preflights, applies the token check, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A request with no Origin header isn't from a page (or is a same-origin GET); the token still
	// decides it below.
	if origin := r.Header.Get("Origin"); origin != "" {
		if _, ok := s.origins[origin]; !ok {
			// Debug, and clipped: a page can send these in a loop with no token, and at warn level
			// a megabyte path each time would rotate the size-capped log, and with it whatever
			// explains a lost recording, out within a second.
			s.log.Debug("bridge: rejected a request from a disallowed origin",
				"origin", clipForLog(origin), "path", clipForLog(r.URL.Path))
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		header := w.Header()
		header.Set("Access-Control-Allow-Origin", origin)
		header.Add("Vary", "Origin")
		if r.Method == http.MethodOptions {
			header.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
			header.Set("Access-Control-Allow-Headers", "Accept, Content-Type, "+TokenHeader)
			header.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if !s.authenticated(r) {
		http.Error(w, "missing or invalid bridge token", http.StatusUnauthorized)
		return
	}
	s.mux.ServeHTTP(w, r)
}

// clipForLog cuts an untrusted value to maxLoggedRequestBytes, on a rune boundary.
func clipForLog(value string) string {
	if len(value) <= maxLoggedRequestBytes {
		return value
	}
	cut := maxLoggedRequestBytes
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "..."
}

func (s *Server) authenticated(r *http.Request) bool {
	provided := r.Header.Get(TokenHeader)
	if provided == "" {
		provided = r.URL.Query().Get(tokenParam)
	}
	return subtle.ConstantTimeCompare([]byte(provided), s.token) == 1
}

// health is the /health body, matching Health in frontend/src/api/client.ts.
type health struct {
	Status        string `json:"status"`
	Version       string `json:"version"`
	DBReady       bool   `json:"dbReady"`
	SchemaVersion int    `json:"schemaVersion"`
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) error {
	return writeJSON(w, http.StatusOK, health{
		Status:        "ok",
		Version:       s.version,
		DBReady:       s.store.Ready(),
		SchemaVersion: s.store.SchemaVersion(),
	})
}
