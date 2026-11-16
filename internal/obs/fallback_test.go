package obs

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// logLines captures what a writer logs, one text-handler line per entry.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// warnings returns the WARN lines logged since the last call.
func (l *logLines) warnings() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var found []string
	for _, line := range strings.Split(l.buf.String(), "\n") {
		if strings.Contains(line, "level=WARN") {
			found = append(found, line)
		}
	}
	l.buf.Reset()
	return found
}

// plentyFree fakes a drive with room to spare, so a test doesn't depend on the machine's own disk.
func plentyFree(string) (uint64, uint64, error) { return 1 << 40, 1 << 41, nil }

// fallbackWriter is a writer whose video folder exists on a drive with room, as on a PC that records.
func (f *configFixture) fallbackWriter(t *testing.T, probe *EncoderProbe, logs *logLines) *ConfigWriter {
	t.Helper()
	if err := os.MkdirAll(f.settings.Get().VideoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writer := NewConfigWriter(ConfigWriterOptions{
		Layout:   f.layout,
		Settings: f.settings,
		Encoders: probe,
		Logger:   slog.New(slog.NewTextHandler(logs, nil)),
	})
	writer.diskSpace = plentyFree
	if err := writer.Configure(); err != nil {
		t.Fatal(err)
	}
	return writer
}

func (f *configFixture) profileEncoders(t *testing.T) (rec, stream string) {
	t.Helper()
	ini := readFile(t, f.layout.ProfileIni())
	rec, _ = iniValue(ini, "SimpleOutput", "RecEncoder")
	stream, _ = iniValue(ini, "SimpleOutput", "StreamEncoder")
	return rec, stream
}

func (f *configFixture) wantProfileEncoder(t *testing.T, want string) {
	t.Helper()
	if rec, stream := f.profileEncoders(t); rec != want || stream != want {
		t.Fatalf("RecEncoder = %q, StreamEncoder = %q, want %q for both", rec, stream, want)
	}
}

// An Intel-only PC: OBS offers QSV on any Intel GPU, so an iGPU whose driver can't open it fails every
// record start. The profile must then name x264 for both encoders, since the default Stream quality
// records with the streaming one.
func TestFallBackToX264SwitchesAnAutoPickedHardwareEncoderForTheRestOfTheProcess(t *testing.T) {
	f := newConfigFixture(t)
	probes := 0
	intel := &EncoderProbe{gpuNames: func() ([]string, error) {
		probes++
		return []string{"Intel(R) UHD Graphics 620"}, nil
	}, log: quietLog()}
	logs := &logLines{}
	writer := f.fallbackWriter(t, intel, logs)
	f.wantProfileEncoder(t, encoderQSV)
	logs.warnings()

	if !writer.FallBackToX264() {
		t.Fatal("an auto-picked QSV should switch")
	}

	f.wantProfileEncoder(t, encoderX264)
	warned := logs.warnings()
	if len(warned) != 1 || !strings.Contains(warned[0], "x264") || !strings.Contains(warned[0], "from="+encoderQSV) {
		t.Fatalf("warnings = %q, want the switch logged once, naming what it switched from", warned)
	}
	// Auto stays Auto: nothing is saved, so the UI keeps showing it.
	if got := f.settings.Get().Encoder; got != "" {
		t.Fatalf("encoder = %q, want the auto sentinel kept", got)
	}
	if got := f.reload(t).Encoder; got != "" {
		t.Fatalf("saved encoder = %q, want the auto sentinel kept", got)
	}
	// A settings save later in the session writes x264 too, without probing again.
	if err := writer.ApplyProfile(); err != nil {
		t.Fatal(err)
	}
	f.wantProfileEncoder(t, encoderX264)
	if probes != 1 {
		t.Fatalf("probes = %d, want 1", probes)
	}
	// One way: nothing is left to switch.
	if writer.FallBackToX264() {
		t.Fatal("a second switch found something to switch")
	}

	// The next launch, a new process, probes again, so a fixed driver gets QSV back.
	if err := f.writer("", "0", intel).Configure(); err != nil {
		t.Fatal(err)
	}
	f.wantProfileEncoder(t, encoderQSV)
}

// The switch is invisible in Settings, where the encoder still reads Auto, so the writer names what it
// switched from, and an encoder changed there puts the probed one back for the next time Auto is picked.
func TestTheFallbackIsNamedUntilAnEncoderChangeDropsIt(t *testing.T) {
	f := newConfigFixture(t)
	probes := 0
	intel := &EncoderProbe{gpuNames: func() ([]string, error) {
		probes++
		return []string{"Intel(R) UHD Graphics 620"}, nil
	}, log: quietLog()}
	writer := f.fallbackWriter(t, intel, &logLines{})

	if got := writer.AutoEncoderFallbackFrom(); got != "" {
		t.Fatalf("fallback from = %q before any switch, want blank", got)
	}
	// Nothing to drop yet: Auto keeps the encoder it probed.
	writer.DropAutoEncoderFallback()
	if err := writer.ApplyProfile(); err != nil {
		t.Fatal(err)
	}
	f.wantProfileEncoder(t, encoderQSV)

	if !writer.FallBackToX264() {
		t.Fatal("an auto-picked QSV should switch")
	}
	if got := writer.AutoEncoderFallbackFrom(); got != encoderQSV {
		t.Fatalf("fallback from = %q, want %q", got, encoderQSV)
	}

	writer.DropAutoEncoderFallback()
	if got := writer.AutoEncoderFallbackFrom(); got != "" {
		t.Fatalf("fallback from = %q after the drop, want blank", got)
	}
	// Dropping only forgets the switch. The caller rewrites the profile, and Auto then names the probed
	// encoder again without asking the GPU a second time.
	f.wantProfileEncoder(t, encoderX264)
	if err := writer.ApplyProfile(); err != nil {
		t.Fatal(err)
	}
	f.wantProfileEncoder(t, encoderQSV)
	if probes != 1 {
		t.Fatalf("probes = %d, want 1", probes)
	}
	// The probed encoder can fail and be switched again.
	if !writer.FallBackToX264() {
		t.Fatal("the encoder put back should switch again")
	}
	if got := writer.AutoEncoderFallbackFrom(); got != encoderQSV {
		t.Fatalf("fallback from = %q after the second switch, want %q", got, encoderQSV)
	}
}

// A switch that couldn't write the profile switched nothing, so there is nothing to name.
func TestAFallbackThatCouldNotWriteTheProfileNamesNothing(t *testing.T) {
	f := newConfigFixture(t)
	intel := &EncoderProbe{gpuNames: func() ([]string, error) {
		return []string{"Intel(R) UHD Graphics 620"}, nil
	}, log: quietLog()}
	writer := f.fallbackWriter(t, intel, &logLines{})
	// The same failure TestAProfileWriteFailureLeavesThePreExistingIniIntact makes.
	if err := os.Mkdir(f.layout.ProfileIni()+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}

	if writer.FallBackToX264() {
		t.Fatal("a profile that can't be written reported a switch")
	}
	if got := writer.AutoEncoderFallbackFrom(); got != "" {
		t.Fatalf("fallback from = %q, want blank", got)
	}
}

func TestFallBackToX264KeepsAnEncoderPickedInSettingsAndSaysSo(t *testing.T) {
	f := newConfigFixture(t)
	f.update(t, func(s *settings.Settings) { s.Encoder = encoderAMF })
	logs := &logLines{}
	writer := f.fallbackWriter(t, nvidiaProbe(), logs)

	if writer.FallBackToX264() {
		t.Fatal("an encoder picked in Settings must be kept")
	}

	f.wantProfileEncoder(t, encoderAMF)
	if got := f.settings.Get().Encoder; got != encoderAMF {
		t.Fatalf("encoder = %q", got)
	}
	if warned := logs.warnings(); len(warned) != 1 || !strings.Contains(warned[0], "picked in Settings") {
		t.Fatalf("warnings = %q", warned)
	}
}

func TestFallBackToX264HasNothingToSwitchOnX264(t *testing.T) {
	f := newConfigFixture(t)
	logs := &logLines{}
	noGPU := f.fallbackWriter(t, probeWith(nil, nil), logs)
	if noGPU.FallBackToX264() {
		t.Fatal("auto already resolved to x264")
	}

	f.update(t, func(s *settings.Settings) { s.Encoder = encoderX264 })
	picked := f.fallbackWriter(t, nvidiaProbe(), logs)
	logs.warnings()
	if picked.FallBackToX264() {
		t.Fatal("x264 picked in Settings has nothing to switch")
	}
	if warned := logs.warnings(); len(warned) != 0 {
		t.Fatalf("warnings = %q, want no advice to pick x264 when x264 is the pick", warned)
	}
}

func TestFallBackToX264ThatCantWriteTheProfileTriesAgainNextTime(t *testing.T) {
	f := newConfigFixture(t)
	writer := f.fallbackWriter(t, nvidiaProbe(), &logLines{})
	// The same failure TestAProfileWriteFailureLeavesThePreExistingIniIntact makes.
	tmp := f.layout.ProfileIni() + ".tmp"
	if err := os.Mkdir(tmp, 0o755); err != nil {
		t.Fatal(err)
	}

	if writer.FallBackToX264() {
		t.Fatal("a switch that couldn't be written reported done")
	}
	f.wantProfileEncoder(t, encoderNVENC)

	// With x264 left cached, this call would find nothing to switch while basic.ini still named the
	// encoder OBS can't open.
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if !writer.FallBackToX264() {
		t.Fatal("the retry should switch")
	}
	f.wantProfileEncoder(t, encoderX264)
}

// The video drive is unplugged. OBS turns every start down before it opens any encoder, a relaunched
// one too, so the starts fail just as a broken encoder's do. Switched anyway, the rest of the process
// would CPU-encode every match once the drive is back.
func TestFallBackToX264LeavesTheEncoderAloneWhileTheVideoFolderIsMissing(t *testing.T) {
	f := newConfigFixture(t)
	logs := &logLines{}
	writer := f.fallbackWriter(t, nvidiaProbe(), logs)
	videos := filepath.Join(f.dir, "unplugged", "DotaVODs")
	f.update(t, func(s *settings.Settings) { s.VideoDir = videos })
	if err := writer.ApplyProfile(); err != nil {
		t.Fatal(err)
	}
	logs.warnings()

	if writer.FallBackToX264() {
		t.Fatal("switched while OBS can't record into the folder at all")
	}

	f.wantProfileEncoder(t, encoderNVENC)
	warned := logs.warnings()
	if len(warned) != 1 || !strings.Contains(warned[0], "DotaVODs") || !strings.Contains(warned[0], "doesn't exist") ||
		strings.Contains(warned[0], "driver") {
		t.Fatalf("warnings = %q, want the missing folder named and not the GPU driver", warned)
	}

	// With the drive back, starts that still fail are the encoder's.
	if err := os.MkdirAll(videos, 0o755); err != nil {
		t.Fatal(err)
	}
	if !writer.FallBackToX264() {
		t.Fatal("should switch once the folder is back")
	}
	f.wantProfileEncoder(t, encoderX264)
}

// OBS turns a start down with under 50 MB free on the folder's drive, before it opens any encoder.
// Exactly 50 MB is enough for it, and then a failing start is the encoder's.
func TestFallBackToX264LeavesTheEncoderAloneWhileTheVideoDriveHasUnder50MBFree(t *testing.T) {
	f := newConfigFixture(t)
	logs := &logLines{}
	writer := f.fallbackWriter(t, nvidiaProbe(), logs)
	free := uint64(obsMinFreeBytes - 1)
	var asked string
	writer.diskSpace = func(path string) (uint64, uint64, error) {
		asked = path
		return free, 1 << 40, nil
	}
	logs.warnings()

	if writer.FallBackToX264() {
		t.Fatal("switched while OBS won't record for lack of space")
	}

	f.wantProfileEncoder(t, encoderNVENC)
	if asked != f.settings.Get().VideoDir {
		t.Fatalf("asked about %q, want the video folder", asked)
	}
	warned := logs.warnings()
	if len(warned) != 1 || !strings.Contains(warned[0], "49 MB free") {
		t.Fatalf("warnings = %q", warned)
	}

	free = obsMinFreeBytes
	if !writer.FallBackToX264() {
		t.Fatal("50 MB is enough for OBS, so the encoder is to blame")
	}
	f.wantProfileEncoder(t, encoderX264)
}

// Advice to change the encoder would send the user after the wrong thing.
func TestFallBackToX264BlamesAMissingFolderBeforeAnEncoderPickedInSettings(t *testing.T) {
	f := newConfigFixture(t)
	f.update(t, func(s *settings.Settings) { s.Encoder = encoderAMF })
	logs := &logLines{}
	writer := f.fallbackWriter(t, nvidiaProbe(), logs)
	f.update(t, func(s *settings.Settings) { s.VideoDir = filepath.Join(f.dir, "gone") })
	logs.warnings()

	if writer.FallBackToX264() {
		t.Fatal("nothing to switch")
	}

	warned := logs.warnings()
	if len(warned) != 1 || !strings.Contains(warned[0], "doesn't exist") || strings.Contains(warned[0], "picked in Settings") {
		t.Fatalf("warnings = %q", warned)
	}
}

// A check that can't be made blames nothing, so a broken encoder still gets x264.
func TestFallBackToX264StillSwitchesWhenTheFreeSpaceCantBeRead(t *testing.T) {
	f := newConfigFixture(t)
	writer := f.fallbackWriter(t, nvidiaProbe(), &logLines{})
	writer.diskSpace = func(string) (uint64, uint64, error) { return 0, 0, errors.New("the volume went away") }

	if !writer.FallBackToX264() {
		t.Fatal("should switch")
	}
	f.wantProfileEncoder(t, encoderX264)
}
