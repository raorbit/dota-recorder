package bridge

import (
	"net/http"

	"github.com/raorbit/dota-recorder-go/internal/setup"
)

// GSISetup installs the Game State Integration cfg that makes Dota post to the app.
type GSISetup interface {
	Install() (setup.InstallResult, error)
	ManualInstructions() (setup.ManualInstructions, error)
	// ListenerURI is the address the cfg points Dota at.
	ListenerURI() string
}

func (s *Server) registerSetupRoutes() {
	s.route("GET /setup/gsi", s.describeGSI)
	s.route("POST /setup/gsi/install", s.installGSI)
	s.route("POST /setup/gsi/install-manual", s.manualGSI)
}

// gsiInfo is what the setup page shows before anything is installed (GsiInfo in client.ts).
type gsiInfo struct {
	ListenerURI string `json:"listenerUri"`
}

// describeGSI names the address Dota has to post to. The page reads it here rather than keeping its
// own copy of the port, which had already drifted once (it still named 0.1.x's 3223), and the port
// changes again at cut-over. It is read-only: unlike the manual instructions it mints no token.
func (s *Server) describeGSI(w http.ResponseWriter, _ *http.Request) error {
	return writeJSON(w, http.StatusOK, gsiInfo{ListenerURI: s.setup.ListenerURI()})
}

// installGSI writes the cfg into the Dota install it finds. Not finding Dota is an answer, not a
// failure: the page then offers the manual route.
func (s *Server) installGSI(w http.ResponseWriter, _ *http.Request) error {
	result, err := s.setup.Install()
	if err != nil {
		s.log.Error("bridge: could not install the GSI cfg", "err", err)
		return serverError("The Game State Integration file could not be written. Try the manual steps instead.")
	}
	return writeJSON(w, http.StatusOK, result)
}

// manualGSI returns the cfg for the user to place by hand, with the folder to put it in when known.
func (s *Server) manualGSI(w http.ResponseWriter, _ *http.Request) error {
	instructions, err := s.setup.ManualInstructions()
	if err != nil {
		s.log.Error("bridge: could not prepare the GSI cfg", "err", err)
		return serverError("The Game State Integration file could not be prepared.")
	}
	return writeJSON(w, http.StatusOK, instructions)
}
