package clip

import (
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestTheThreeFfmpegInvocationsMatchTheOriginal(t *testing.T) {
	src, out := `C:\v\m.mp4`, `C:\v\clips\1-clip-2.mp4`
	if got := copyArgs(src, "30.000", "15.000", out); !slices.Equal(got, []string{
		"-y", "-ss", "30.000", "-i", src, "-t", "15.000", "-c", "copy", out,
	}) {
		t.Errorf("copy = %q", got)
	}
	if got := reencodeArgs(src, "30.000", "15.000", out); !slices.Equal(got, []string{
		"-y", "-ss", "30.000", "-i", src, "-t", "15.000",
		"-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", out,
	}) {
		t.Errorf("re-encode = %q", got)
	}
	thumb := `C:\v\clips\thumbs\1-clip-2.jpg`
	if got := thumbnailArgs(out, "7.500", thumb); !slices.Equal(got, []string{
		"-y", "-ss", "7.500", "-i", out, "-frames:v", "1",
		"-vf", "scale=w='min(480,iw)':h=-2", "-q:v", "3", thumb,
	}) {
		t.Errorf("thumbnail = %q", got)
	}
}

func TestSecondsAreWrittenWithThreeDecimalsAndADot(t *testing.T) {
	if got := formatSeconds(1.5); got != "1.500" {
		t.Fatalf("formatSeconds(1.5) = %q", got)
	}
}

func TestTheTimeoutScalesWithLengthBetweenTheFloorAndTheCeiling(t *testing.T) {
	cases := map[float64]time.Duration{
		0:       minTimeout,
		30:      minTimeout,
		300:     15 * time.Minute,
		100_000: maxTimeout,
	}
	for seconds, want := range cases {
		if got := clipTimeout(seconds); got != want {
			t.Errorf("clipTimeout(%v) = %v, want %v", seconds, got, want)
		}
	}
}

// notAnExecutable is a real file that isn't a program, so every ffmpeg run fails to start, at once
// and without depending on PATH.
func notAnExecutable(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "not-ffmpeg.txt")
	if err := os.WriteFile(path, []byte("this is not an executable"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAClipWithAnUnrunnableFfmpegFailsQuickly(t *testing.T) {
	dir := t.TempDir()
	clipper := NewClipper(notAnExecutable(t, dir), nil, quietLog())
	source := filepath.Join(dir, "source.mp4")
	if err := os.WriteFile(source, []byte("not really a video"), 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "clip.mp4")

	_, err := clipper.Clip(background, source, 1, 2, output)

	if err == nil || !strings.Contains(err.Error(), "ffmpeg failed to generate clip") {
		t.Fatalf("err = %v", err)
	}
	if exists(output) {
		t.Fatal("an output was left behind")
	}
}

func TestAThumbnailWithAnUnrunnableFfmpegFailsQuickly(t *testing.T) {
	dir := t.TempDir()
	clipper := NewClipper(notAnExecutable(t, dir), nil, quietLog())
	source := filepath.Join(dir, "source.mp4")
	if err := os.WriteFile(source, []byte("not really a video"), 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "thumb.jpg")

	_, err := clipper.Thumbnail(background, source, 1, output)

	if err == nil || !strings.Contains(err.Error(), "ffmpeg failed to generate thumbnail") {
		t.Fatalf("err = %v", err)
	}
	if exists(output) {
		t.Fatal("an output was left behind")
	}
}

// realFfmpeg finds build/ffmpeg/ffmpeg.exe in the repo root or above it, since a worktree sits
// inside the checkout that holds the build folder. CI has none and skips.
func realFfmpeg(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		candidate := filepath.Join(dir, "build", "ffmpeg", "ffmpeg.exe")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skip("no build/ffmpeg/ffmpeg.exe in the repo")
		}
		dir = parent
	}
}

// testInput renders three seconds of test pattern and tone at size, so the cut has real codecs.
func testInput(t *testing.T, ffmpeg, output, size string) {
	t.Helper()
	cmd := exec.Command(ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc=duration=3:size="+size+":rate=15",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=3",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest", output)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := cmd.CombinedOutput(); err != nil || outputSize(output) == 0 {
		t.Skipf("could not generate the test input: %v\n%s", err, out)
	}
}

func jpegSize(t *testing.T, path string) (int, int) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	config, err := jpeg.DecodeConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	return config.Width, config.Height
}

func TestARealFfmpegCutsAClipAndAThumbnail(t *testing.T) {
	ffmpeg := realFfmpeg(t)
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mp4")
	testInput(t, ffmpeg, source, "160x120")
	job := &recordingJob{}
	clipper := NewClipper(ffmpeg, job, quietLog())

	clipOut := filepath.Join(dir, "clip.mp4")
	result, err := clipper.Clip(background, source, 0.5, 1, clipOut)
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != clipOut || result.SizeBytes <= 0 || outputSize(clipOut) != result.SizeBytes {
		t.Fatalf("result = %+v, file size %d", result, outputSize(clipOut))
	}

	thumbOut := filepath.Join(dir, "thumb.jpg")
	thumb, err := clipper.Thumbnail(background, clipOut, 0.5, thumbOut)
	if err != nil {
		t.Fatal(err)
	}
	if thumb != thumbOut || outputSize(thumbOut) <= 0 {
		t.Fatalf("thumbnail = %q, size %d", thumb, outputSize(thumbOut))
	}
	// A source narrower than the cap keeps its size: the filter never upscales.
	if w, h := jpegSize(t, thumbOut); w != 160 || h != 120 {
		t.Fatalf("thumbnail is %dx%d, want 160x120", w, h)
	}
	if job.count() != 2 {
		t.Fatalf("job assignments = %d, want one per ffmpeg run", job.count())
	}
}

type recordingJob struct {
	mu   sync.Mutex
	pids []int
}

func (j *recordingJob) Assign(pid int) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pids = append(j.pids, pid)
	return nil
}

func (j *recordingJob) count() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.pids)
}

func TestARealFfmpegScalesAWideThumbnailToTheCap(t *testing.T) {
	ffmpeg := realFfmpeg(t)
	dir := t.TempDir()
	source := filepath.Join(dir, "wide.mp4")
	testInput(t, ffmpeg, source, "960x540")
	clipper := NewClipper(ffmpeg, nil, quietLog())

	thumbOut := filepath.Join(dir, "thumb.jpg")
	if _, err := clipper.Thumbnail(background, source, 0.5, thumbOut); err != nil {
		t.Fatal(err)
	}

	if w, h := jpegSize(t, thumbOut); w != ThumbnailMaxWidth || h != 270 {
		t.Fatalf("thumbnail is %dx%d, want %dx270", w, h, ThumbnailMaxWidth)
	}
}
