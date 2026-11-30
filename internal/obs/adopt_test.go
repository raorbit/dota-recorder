package obs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// An install that updates into this app brings 0.1.x's settings, with the password and port 0.1.x gave
// its OBS, and the OBS folder 0.1.x ran, with whatever obs-websocket config that OBS last had. This
// app's OBS has to come up on the settings' password and port, because that is what the app dials, so
// the config is written again from the settings at every start, and the settings are left as 0.1.x
// saved them: a new password would only be one more thing a rollback to 0.1.x has to cope with.
func TestAnAdoptedInstallsOBSIsConfiguredWithTheCredentialsItsSettingsCarry(t *testing.T) {
	f := newConfigFixture(t)
	if err := f.settings.Update(func(s *settings.Settings) {
		s.OBSPassword = "password-from-0.1.x"
		s.OBSPort = 4466
	}); err != nil {
		t.Fatal(err)
	}
	// What the folder may hold: a config from before the password was last changed, on OBS's own
	// default port, with the server switched off by hand.
	stale := `{"alerts_enabled":false,"auth_required":false,"first_load":false,"server_enabled":false,"server_password":"an-older-one","server_port":4455}`
	if err := os.MkdirAll(filepath.Dir(f.layout.WebsocketConfig()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.layout.WebsocketConfig(), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}

	f.configure(t)

	var cfg map[string]any
	if err := json.Unmarshal([]byte(readFile(t, f.layout.WebsocketConfig())), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["server_enabled"] != true || cfg["auth_required"] != true ||
		cfg["server_port"] != float64(4466) || cfg["server_password"] != "password-from-0.1.x" {
		t.Fatalf("OBS would come up on %v, and the app dials port 4466 with 0.1.x's password", cfg)
	}
	if got := f.reload(t); got.OBSPassword != "password-from-0.1.x" || got.OBSPort != 4466 {
		t.Fatalf("the settings now hold port %d and another password: %v", got.OBSPort, got.OBSPassword != "password-from-0.1.x")
	}

	// The next start writes the same again, and still keeps the password.
	f.configure(t)
	if got := f.reload(t); got.OBSPassword != "password-from-0.1.x" {
		t.Fatal("the second start replaced the password")
	}
}

// A port in the settings that isn't the managed one is the user's edit, in 0.1.x as here, and it is
// the one OBS gets: the app dials what the settings say.
func TestAnAdoptedInstallKeepsAPortItsSettingsNameEvenIfItIsNotTheManagedOne(t *testing.T) {
	f := newConfigFixture(t)
	if err := f.settings.Update(func(s *settings.Settings) {
		s.OBSPassword = "password-from-0.1.x"
		s.OBSPort = 4999
	}); err != nil {
		t.Fatal(err)
	}

	f.configure(t)

	var cfg map[string]any
	if err := json.Unmarshal([]byte(readFile(t, f.layout.WebsocketConfig())), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["server_port"] != float64(4999) {
		t.Fatalf("OBS would listen on %v, and the settings say 4999", cfg["server_port"])
	}
}
