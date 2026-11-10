package clip

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

const (
	// minTimeout is the floor on any one ffmpeg run, so a hung process can't hold the worker, and
	// with it the maintenance lock, forever. It covers a stream copy or a thumbnail of any length.
	minTimeout = 10 * time.Minute

	// reencodePerSecond is the budget per second of clip for the re-encode fallback, whose cost grows
	// with length: three times realtime is well above veryfast on weak hardware.
	reencodePerSecond = 3 * time.Second

	// maxTimeout is the ceiling whatever the length. staleGenerating must stay above three of these,
	// or a long render that is still running gets re-pended and cut a second time.
	maxTimeout = 30 * time.Minute

	// ThumbnailMaxWidth caps a clip thumbnail's width in pixels. The UI draws them at 30 to 44 px, so
	// a full 1080p frame was about 8 MB of decoded image per row. A narrower source isn't upscaled.
	ThumbnailMaxWidth = 480

	// tailLines is how much of ffmpeg's output an error carries.
	tailLines = 8
	// outputKeep bounds what is kept of ffmpeg's output while it runs. A long re-encode prints a
	// progress line every half second.
	outputKeep = 16 << 10

	// waitDelay bounds the wait for ffmpeg's pipe after it was killed or exited.
	waitDelay = 5 * time.Second
)

// JobAssigner puts a started process into the app's Job Object, so ffmpeg dies with the app.
// *procs.Job satisfies it.
type JobAssigner interface {
	Assign(pid int) error
}

// ClipResult is a rendered clip's path and size.
type ClipResult struct {
	Output    string
	SizeBytes int64
}

// Clipper runs ffmpeg to cut a stretch of a recording into its own file and to grab a thumbnail.
//
// The fast path is a stream copy with -ss before -i and a -t duration, which lands on the nearest
// keyframe: close enough for a clip, and no re-encode. If the copy fails, or leaves a missing or
// empty file, it tries once more with an x264 veryfast and AAC re-encode, slower but frame-accurate
// and tolerant of containers a copy chokes on.
type Clipper struct {
	ffmpeg string
	job    JobAssigner
	log    *slog.Logger
}

// NewClipper returns a Clipper over the ffmpeg executable at path. A bare "ffmpeg" is looked up on
// PATH, as is a blank path, so a dev run with ffmpeg on PATH still works. job may be nil.
func NewClipper(path string, job JobAssigner, logger *slog.Logger) *Clipper {
	if strings.TrimSpace(path) == "" {
		path = "ffmpeg"
	}
	return &Clipper{ffmpeg: path, job: job, log: logger}
}

// Clip cuts [startS, startS+durationS) of source into output, whose folder must exist.
func (c *Clipper) Clip(ctx context.Context, source string, startS, durationS float64, output string) (ClipResult, error) {
	start := formatSeconds(math.Max(0, startS))
	duration := formatSeconds(math.Max(0, durationS))
	timeout := clipTimeout(durationS)

	copied := c.run(ctx, copyArgs(source, start, duration, output), output, timeout)
	if copied.succeeded() {
		return ClipResult{Output: output, SizeBytes: copied.size}, nil
	}
	if err := ctx.Err(); err != nil {
		return ClipResult{}, fmt.Errorf("ffmpeg stopped cutting clip %s: %w", output, err)
	}
	c.log.Warn("clip: stream copy failed, retrying with a re-encode", "exit", copied.exit, "source", source, "output", output)

	reencoded := c.run(ctx, reencodeArgs(source, start, duration, output), output, timeout)
	if reencoded.succeeded() {
		return ClipResult{Output: output, SizeBytes: reencoded.size}, nil
	}
	if err := ctx.Err(); err != nil {
		return ClipResult{}, fmt.Errorf("ffmpeg stopped cutting clip %s: %w", output, err)
	}
	timedOut := ""
	if copied.timedOut || reencoded.timedOut {
		timedOut = fmt.Sprintf(", timed out after %d min", int(timeout/time.Minute))
	}
	return ClipResult{}, fmt.Errorf("ffmpeg failed to generate clip %s (copy exit=%d, re-encode exit=%d%s). Last output:\n%s",
		output, copied.exit, reencoded.exit, timedOut, reencoded.tail())
}

// Thumbnail grabs one JPEG frame of source at atS into output, whose folder must exist.
func (c *Clipper) Thumbnail(ctx context.Context, source string, atS float64, output string) (string, error) {
	grab := c.run(ctx, thumbnailArgs(source, formatSeconds(math.Max(0, atS)), output), output, minTimeout)
	if grab.succeeded() {
		return output, nil
	}
	return "", fmt.Errorf("ffmpeg failed to generate thumbnail %s (exit=%d). Last output:\n%s", output, grab.exit, grab.tail())
}

func copyArgs(source, start, duration, output string) []string {
	return []string{"-y", "-ss", start, "-i", source, "-t", duration, "-c", "copy", output}
}

func reencodeArgs(source, start, duration, output string) []string {
	return []string{"-y", "-ss", start, "-i", source, "-t", duration,
		"-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", output}
}

func thumbnailArgs(source, at, output string) []string {
	// The width is capped and the height follows in even pixels. The quotes keep min()'s comma away
	// from ffmpeg's option separator, and with no shell involved they reach the filter parser as is.
	return []string{"-y", "-ss", at, "-i", source, "-frames:v", "1",
		"-vf", "scale=w='min(" + strconv.Itoa(ThumbnailMaxWidth) + ",iw)':h=-2",
		"-q:v", "3", output}
}

// attempt is one ffmpeg run. exit is 0 only for a clean exit that left a non-empty file, and -1 when
// ffmpeg couldn't start, timed out, was stopped, or exited 0 with nothing written.
type attempt struct {
	exit     int
	size     int64
	output   string
	timedOut bool
}

func (a attempt) succeeded() bool {
	return a.exit == 0 && a.size > 0
}

func (a attempt) tail() string {
	if strings.TrimSpace(a.output) == "" {
		return ""
	}
	lines := strings.Split(strings.TrimRight(a.output, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-tailLines):], "\n")
}

func (c *Clipper) run(ctx context.Context, args []string, output string, timeout time.Duration) attempt {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c.log.Debug("clip: running ffmpeg", "args", strings.Join(args, " "))
	out := &tailBuffer{}
	cmd := exec.CommandContext(runCtx, c.ffmpeg, args...)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = waitDelay
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		c.log.Warn("clip: could not run ffmpeg", "output", output, "err", err)
		return attempt{exit: -1, output: err.Error()}
	}
	if c.job != nil {
		// A short run can exit before this, which is harmless.
		if err := c.job.Assign(cmd.Process.Pid); err != nil {
			c.log.Debug("clip: could not put ffmpeg in the job object", "err", err)
		}
	}
	err := cmd.Wait()

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		c.log.Warn("clip: ffmpeg timed out and was killed", "minutes", int(timeout/time.Minute), "output", output)
		return attempt{exit: -1, output: out.String(), timedOut: true}
	}
	if ctx.Err() != nil {
		c.log.Warn("clip: ffmpeg stopped by shutdown", "output", output)
		return attempt{exit: -1, output: out.String()}
	}
	exit := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return attempt{exit: -1, output: out.String() + err.Error()}
		}
		exit = exitErr.ExitCode()
	}
	size := outputSize(output)
	if exit == 0 && size == 0 {
		exit = -1
	}
	return attempt{exit: exit, size: size, output: out.String()}
}

func outputSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	return info.Size()
}

// formatSeconds writes plain seconds with three decimals and a dot whatever the locale.
func formatSeconds(seconds float64) string {
	return strconv.FormatFloat(seconds, 'f', 3, 64)
}

// clipTimeout is the cap on one run for a clip of durationS: the floor, or the re-encode budget for
// the length, whichever is more, up to the ceiling.
func clipTimeout(durationS float64) time.Duration {
	scaled := time.Duration(math.Ceil(math.Max(0, durationS)*float64(reencodePerSecond/time.Millisecond))) * time.Millisecond
	return min(maxTimeout, max(minTimeout, scaled))
}

// tailBuffer keeps the last outputKeep bytes written to it, safe for ffmpeg's two pipes at once.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - outputKeep; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	// ffmpeg ends its progress lines with a carriage return.
	return strings.ReplaceAll(strings.ReplaceAll(string(b.buf), "\r\n", "\n"), "\r", "\n")
}
