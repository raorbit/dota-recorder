package obs

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

func probeWith(names []string, err error) *EncoderProbe {
	return &EncoderProbe{gpuNames: func() ([]string, error) { return names, err }, log: quietLog()}
}

func nvidiaProbe() *EncoderProbe { return probeWith([]string{"NVIDIA GeForce RTX 4070"}, nil) }

type configFixture struct {
	dir      string
	layout   Layout
	settings *settings.Store
}

func newConfigFixture(t *testing.T) *configFixture {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.Load(filepath.Join(dir, "data"), filepath.Join(dir, "video"), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	return &configFixture{dir: dir, layout: NewLayout(filepath.Join(dir, "obs")), settings: store}
}

func (f *configFixture) writer(source, version string, probe *EncoderProbe) *ConfigWriter {
	return NewConfigWriter(ConfigWriterOptions{
		Layout:    f.layout,
		Settings:  f.settings,
		Encoders:  probe,
		SourceDir: source,
		Version:   version,
		Logger:    quietLog(),
	})
}

func (f *configFixture) configure(t *testing.T) {
	t.Helper()
	if err := f.writer("", "0", nvidiaProbe()).Configure(); err != nil {
		t.Fatalf("Configure: %v", err)
	}
}

func (f *configFixture) reload(t *testing.T) *settings.Settings {
	t.Helper()
	store, err := settings.Load(filepath.Join(f.dir, "data"), filepath.Join(f.dir, "video"), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	return store.Get()
}

func (f *configFixture) update(t *testing.T, mutate func(*settings.Settings)) {
	t.Helper()
	if err := f.settings.Update(mutate); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func wantContains(t *testing.T, haystack string, needles ...string) {
	t.Helper()
	for _, needle := range needles {
		if !strings.Contains(haystack, needle) {
			t.Errorf("missing %q in:\n%s", needle, haystack)
		}
	}
}

func TestGeneratesAndPersistsCredentialsIdempotently(t *testing.T) {
	f := newConfigFixture(t)

	f.configure(t)
	password := f.settings.Get().OBSPassword
	if len(password) < 20 {
		t.Fatalf("password = %q", password)
	}
	if f.settings.Get().OBSPort != settings.ManagedOBSPort {
		t.Fatalf("port = %d", f.settings.Get().OBSPort)
	}

	f.configure(t)
	if f.settings.Get().OBSPassword != password {
		t.Fatal("a second run must not rotate the password")
	}
	if f.reload(t).OBSPassword != password {
		t.Fatal("the password must be persisted")
	}
}

// Until the cut-over this was 4467, away from 0.1.x. An install that updates into this app has 4466
// in its settings and in its firewall rule, so the managed port has to be that one.
func TestTheManagedPortIsTheOneAnUpdatedInstallAlreadyUses(t *testing.T) {
	if settings.ManagedOBSPort != 4466 {
		t.Fatalf("port = %d: an install that came from 0.1.x has 4466 in its settings and its firewall rule", settings.ManagedOBSPort)
	}
}

func TestWritesTheWebsocketModuleConfig(t *testing.T) {
	f := newConfigFixture(t)

	f.configure(t)

	var cfg map[string]any
	if err := json.Unmarshal([]byte(readFile(t, f.layout.WebsocketConfig())), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["server_enabled"] != true || cfg["auth_required"] != true ||
		cfg["server_port"] != float64(4466) || cfg["server_password"] != f.settings.Get().OBSPassword {
		t.Fatalf("config = %v", cfg)
	}
}

// A fresh OBS opened its wizard, which disables outputs while open. Hidden in the tray, it silently
// swallowed every StartRecord of the first live match.
func TestAFreshInstallMarksFirstRunDone(t *testing.T) {
	f := newConfigFixture(t)

	f.configure(t)

	if got := readFile(t, f.layout.UserIni()); got != "[General]\nFirstRun=true\n" {
		t.Fatalf("user.ini = %q", got)
	}
}

// A cosmetic write must never cost the profile that records.
func TestAnUnreadableUserIniStillWritesTheProfileAndCompletes(t *testing.T) {
	f := newConfigFixture(t)
	if err := os.MkdirAll(f.layout.UserIni(), 0o755); err != nil {
		t.Fatal(err)
	}

	f.configure(t)

	wantContains(t, readFile(t, f.layout.ProfileIni()), "Mode=Simple")
	if !isFile(f.layout.WebsocketConfig()) {
		t.Error("the websocket config is missing")
	}
}

func TestAnUnwritableUserIniStillWritesTheProfileAndCompletes(t *testing.T) {
	f := newConfigFixture(t)
	if err := os.MkdirAll(f.layout.UserIni()+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}

	f.configure(t)

	wantContains(t, readFile(t, f.layout.ProfileIni()), "Mode=Simple")
	if isFile(f.layout.UserIni()) {
		t.Error("user.ini shouldn't exist")
	}
}

func TestFirstRunDoneMergesIntoOBSsOwnUserIni(t *testing.T) {
	obs := "\uFEFF[General]\nPre19Defaults=false\nConfirmOnExit=true\n\n[BasicWindow]\nPreviewEnabled=true\n"
	merged := withFirstRunDone(obs)
	want := "\uFEFF[General]\nFirstRun=true\nPre19Defaults=false\nConfirmOnExit=true\n\n[BasicWindow]\nPreviewEnabled=true\n"
	if merged != want {
		t.Fatalf("merged = %q", merged)
	}
	if got := withFirstRunDone(merged); got != merged {
		t.Fatalf("not idempotent: %q", got)
	}
	if got := withFirstRunDone("[General]\r\nFirstRun=false\r\nX=1\r\n"); got != "[General]\r\nFirstRun=true\r\nX=1\r\n" {
		t.Fatalf("got %q", got)
	}
	if got := withFirstRunDone("[Other]\nFirstRun=false\n"); got != "[General]\nFirstRun=true\n\n[Other]\nFirstRun=false\n" {
		t.Fatalf("got %q", got)
	}
}

func TestWritesASimpleOutputProfileWithTheProbedEncoder(t *testing.T) {
	f := newConfigFixture(t)
	f.update(t, func(s *settings.Settings) { s.Resolution = "2560x1440" })

	f.configure(t)

	ini := readFile(t, f.layout.ProfileIni())
	wantContains(t, ini, "Mode=Simple", "RecFormat2=hybrid_mp4", "RecEncoder=nvenc", "BaseCX=2560", "BaseCY=1440",
		"FilePath="+strings.ReplaceAll(f.settings.Get().VideoDir, `\`, `/`))
	if strings.Contains(ini, `\`) {
		t.Errorf("a backslash is an escape in OBS's INI form:\n%s", ini)
	}
	// Not persisted, so the UI keeps showing Auto and a GPU swap re-probes on the next launch.
	if f.settings.Get().Encoder != "" {
		t.Errorf("encoder = %q, want the auto sentinel kept", f.settings.Get().Encoder)
	}
}

// With the default monitoring device, removing the desktop capture could crash OBS (noMonitoringDevice).
func TestTheProfileNamesAMonitoringDeviceNoCaptureCanMatch(t *testing.T) {
	f := newConfigFixture(t)

	f.configure(t)

	wantContains(t, readFile(t, f.layout.ProfileIni()),
		"MonitoringDeviceId=dotarec-no-monitoring", "MonitoringDeviceName=dotarec-no-monitoring")
}

func TestWritesTheUsersVideoControlsIntoTheProfile(t *testing.T) {
	f := newConfigFixture(t)
	f.update(t, func(s *settings.Settings) {
		s.FPS = 30
		s.Quality = "Stream"
		s.Format = "mkv"
	})

	f.configure(t)

	wantContains(t, readFile(t, f.layout.ProfileIni()), "FPSCommon=30", "RecQuality=Stream", "RecFormat2=mkv", "FPSType=0")
}

// iniValue reads one key of one section, as OBS's config reader would.
func iniValue(ini, section, key string) (string, bool) {
	current := ""
	for _, line := range strings.Split(strings.ReplaceAll(ini, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			current = line[1 : len(line)-1]
			continue
		}
		if name, value, ok := strings.Cut(line, "="); ok && current == section && name == key {
			return value, true
		}
	}
	return "", false
}

// In Simple output mode OBS records the "Stream" quality ("Same as stream") with the streaming encoder
// and never reads RecEncoder, so at the default quality a probed AMD or Intel encoder was ignored and
// Dota shared its CPU with x264. Lossless isn't listed: OBS records it with its own lossless codec and
// reads neither key.
func TestTheEncoderIsWrittenWhereOBSReadsItAtEveryQuality(t *testing.T) {
	for _, tc := range []struct{ quality, key string }{
		{"Stream", "StreamEncoder"},
		{"Small", "RecEncoder"},
		{"HQ", "RecEncoder"},
	} {
		t.Run(tc.quality, func(t *testing.T) {
			f := newConfigFixture(t)
			f.update(t, func(s *settings.Settings) { s.Quality = tc.quality })

			if err := f.writer("", "0", probeWith([]string{"AMD Radeon RX 7800 XT"}, nil)).Configure(); err != nil {
				t.Fatal(err)
			}

			ini := readFile(t, f.layout.ProfileIni())
			if got, _ := iniValue(ini, "SimpleOutput", tc.key); got != encoderAMF {
				t.Fatalf("[SimpleOutput] %s = %q, want %q in:\n%s", tc.key, got, encoderAMF, ini)
			}
		})
	}
}

func TestAManualEncoderOverrideIsWrittenVerbatimAndNotProbed(t *testing.T) {
	f := newConfigFixture(t)
	f.update(t, func(s *settings.Settings) { s.Encoder = "x264" })

	f.configure(t)

	wantContains(t, readFile(t, f.layout.ProfileIni()), "RecEncoder=x264", "StreamEncoder=x264")
	if f.settings.Get().Encoder != "x264" {
		t.Errorf("encoder = %q", f.settings.Get().Encoder)
	}
}

func TestABlankEncoderFallsBackToX264InTheProfile(t *testing.T) {
	f := newConfigFixture(t)

	if err := f.writer("", "0", probeWith(nil, nil)).Configure(); err != nil {
		t.Fatal(err)
	}

	wantContains(t, readFile(t, f.layout.ProfileIni()), "RecEncoder=x264")
}

func TestApplyProfileRewritesTheIniWithoutOtherSideEffects(t *testing.T) {
	f := newConfigFixture(t)
	writer := f.writer("", "0", nvidiaProbe())
	if err := writer.Configure(); err != nil {
		t.Fatal(err)
	}
	f.update(t, func(s *settings.Settings) { s.Quality = "Lossless" })

	if err := writer.ApplyProfile(); err != nil {
		t.Fatal(err)
	}

	wantContains(t, readFile(t, f.layout.ProfileIni()), "RecQuality=Lossless")
}

func writeBundle(t *testing.T, root string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestFirstRunCopyMaterializesOBSAndIsIdempotent(t *testing.T) {
	f := newConfigFixture(t)
	source := writeBundle(t, filepath.Join(f.dir, "bundle"), map[string]string{
		"bin/64bit/obs64.exe": "MZ",
		"data/locale.txt":     "en-US",
	})
	writer := f.writer(source, "32.1.2", nvidiaProbe())

	if err := writer.Configure(); err != nil {
		t.Fatal(err)
	}

	if !isFile(f.layout.OBS64()) || !isFile(filepath.Join(f.layout.Root(), "data", "locale.txt")) || !isFile(f.layout.PortableMarker()) {
		t.Fatal("the copy is incomplete")
	}
	if got := strings.TrimSpace(readFile(t, f.layout.VersionStamp())); got != "32.1.2" {
		t.Fatalf("stamp = %q", got)
	}

	copied := filepath.Join(f.layout.Root(), "data", "locale.txt")
	os.WriteFile(copied, []byte("TOUCHED"), 0o644)
	if err := writer.Configure(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, copied); got != "TOUCHED" {
		t.Fatalf("the same version re-copied: %q", got)
	}
}

func TestAVersionBumpReCopiesAndPrunesStaleFiles(t *testing.T) {
	f := newConfigFixture(t)
	v1 := writeBundle(t, filepath.Join(f.dir, "bundle-v1"), map[string]string{
		"bin/64bit/obs64.exe":              "MZ",
		"obs-plugins/64bit/old-plugin.dll": "OLD",
	})
	if err := f.writer(v1, "32.1.2", nvidiaProbe()).Configure(); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(f.layout.Root(), "obs-plugins", "64bit", "old-plugin.dll")
	if !isFile(stale) {
		t.Fatal("v1's plugin should be there")
	}
	userScene := filepath.Join(f.layout.Root(), "config", "obs-studio", "user-scene.json")
	writeBundle(t, filepath.Dir(userScene), map[string]string{"user-scene.json": "KEEP"})

	v2 := writeBundle(t, filepath.Join(f.dir, "bundle-v2"), map[string]string{
		"bin/64bit/obs64.exe":              "MZ2",
		"obs-plugins/64bit/new-plugin.dll": "NEW",
	})
	if err := f.writer(v2, "33.0.0", nvidiaProbe()).Configure(); err != nil {
		t.Fatal(err)
	}

	if isFile(stale) {
		t.Error("v1's plugin should be gone")
	}
	if !isFile(filepath.Join(f.layout.Root(), "obs-plugins", "64bit", "new-plugin.dll")) {
		t.Error("v2's plugin is missing")
	}
	if got := strings.TrimSpace(readFile(t, f.layout.VersionStamp())); got != "33.0.0" {
		t.Errorf("stamp = %q", got)
	}
	if got := readFile(t, userScene); got != "KEEP" {
		t.Errorf("config was not preserved: %q", got)
	}
}

func TestSkipsTheCopyButStillWritesConfigWhenThereIsNoSource(t *testing.T) {
	f := newConfigFixture(t)

	f.configure(t)

	if isFile(f.layout.OBS64()) {
		t.Error("nothing should have been copied")
	}
	if !isFile(f.layout.WebsocketConfig()) || !isFile(f.layout.ProfileIni()) {
		t.Error("the config is missing")
	}
}

func TestAProfileWriteFailureLeavesThePreExistingIniIntact(t *testing.T) {
	f := newConfigFixture(t)
	writer := f.writer("", "0", nvidiaProbe())
	if err := writer.Configure(); err != nil {
		t.Fatal(err)
	}
	original := readFile(t, f.layout.ProfileIni())
	if err := os.Mkdir(f.layout.ProfileIni()+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	f.update(t, func(s *settings.Settings) { s.Quality = "Lossless" })

	if err := writer.ApplyProfile(); err == nil {
		t.Fatal("expected a failure")
	}

	if got := readFile(t, f.layout.ProfileIni()); got != original {
		t.Fatalf("the failed write touched the profile:\n%s", got)
	}
}

func TestAVideoDirContainingATokenIsWrittenVerbatim(t *testing.T) {
	f := newConfigFixture(t)
	f.update(t, func(s *settings.Settings) {
		s.VideoDir = `D:\clips\@FPS@\dota`
		s.FPS = 30
	})

	f.configure(t)

	wantContains(t, readFile(t, f.layout.ProfileIni()), "FilePath=D:/clips/@FPS@/dota", "FPSCommon=30")
}

func TestParseResolutionFallsBackOnGarbage(t *testing.T) {
	for input, want := range map[string][2]int{
		"":         {1920, 1080},
		"garbage":  {1920, 1080},
		"1280x720": {1280, 720},
		"0x720":    {1920, 1080},
		"1280X720": {1280, 720},
	} {
		if w, h := ParseResolution(input); w != want[0] || h != want[1] {
			t.Errorf("ParseResolution(%q) = %d, %d", input, w, h)
		}
	}
}

func TestEncoderDetection(t *testing.T) {
	for _, c := range []struct {
		names []string
		want  string
	}{
		{[]string{"NVIDIA GeForce RTX 4070"}, "nvenc"},
		{[]string{"AMD Radeon RX 7800 XT"}, "amd"},
		{[]string{"Radeon RX 580 Series"}, "amd"},
		{[]string{"Intel(R) UHD Graphics 770"}, "qsv"},
		{[]string{"Microsoft Basic Display Adapter"}, "x264"},
		{nil, "x264"},
		{[]string{"Intel(R) UHD Graphics", "NVIDIA GeForce RTX 4090"}, "nvenc"},
	} {
		if got := probeWith(c.names, nil).Detect(); got != c.want {
			t.Errorf("%v: got %q, want %q", c.names, got, c.want)
		}
	}
}

func TestEnumerationFailureFallsBackToX264(t *testing.T) {
	if got := probeWith(nil, errors.New("WMI unavailable")).Detect(); got != "x264" {
		t.Fatalf("got %q", got)
	}
}
