// Package clip cuts clips out of match recordings with ffmpeg, in the background and one at a time,
// and tells the UI how each one is going. A clip is either manual, a stretch the user picked, or
// auto, cut around a rampage when a match finalizes.
//
// A clip row starts pending, a worker claims it as generating, and it ends ready or failed. Every
// step is a compare-and-set on the row, so a clip dispatched twice is cut once, and a worker that
// lost its row to the self-heal never overwrites the one that took it over.
package clip

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	// maxClipSeconds caps a clip's length. The range isn't clamped to the match duration, so this is
	// the only bound on an unreasonable request.
	maxClipSeconds = 4 * 60 * 60
	// maxLabelChars caps a label, counted in UTF-16 units as 0.1.x did.
	maxLabelChars = 200

	// queueCapacity is how many dispatched clips can wait for the worker. Past that a clip stays
	// pending and the sweep picks it up, so a burst of rampages never blocks the state machine.
	queueCapacity = 50
)

// Publisher sends an event to every open window. The bridge's hub satisfies it.
type Publisher interface {
	Publish(kind string, payload any)
}

type noPublisher struct{}

func (noPublisher) Publish(string, any) {}

// ErrNoMatch is wrapped by the ValidationError for a clip of a match that doesn't exist.
var ErrNoMatch = errors.New("clip: no such match")

// ValidationError is a clip request the service refused. Message is meant for the user, as the 400
// body.
type ValidationError struct {
	Message string
	err     error
}

func (e *ValidationError) Error() string { return e.Message }

func (e *ValidationError) Unwrap() error { return e.err }

func invalid(format string, args ...any) *ValidationError {
	return &ValidationError{Message: fmt.Sprintf(format, args...)}
}

// cutter is the Clipper as the service uses it, so tests can stand in for ffmpeg.
type cutter interface {
	Clip(ctx context.Context, source string, startS, durationS float64, output string) (ClipResult, error)
	Thumbnail(ctx context.Context, source string, atS float64, output string) (string, error)
}

// Options wires a Service.
type Options struct {
	Store       *store.Store
	Settings    *settings.Store
	Publisher   Publisher // optional
	Clock       clock.Source
	Logger      *slog.Logger
	FFmpeg      string      // the ffmpeg executable
	Job         JobAssigner // optional: the Job Object each ffmpeg joins
	Maintenance sync.Locker // the lock everything that moves or deletes recordings takes
}

// Service creates clips and generates them. Create and its variants may be called from any
// goroutine. Generation happens only inside Run.
type Service struct {
	store     *store.Store
	settings  *settings.Store
	publisher Publisher
	clock     clock.Source
	log       *slog.Logger
	clipper   cutter
	lock      sync.Locker

	queue    chan int64
	dispatch func(id int64) bool

	// bootMillis is the cutoff for the boot reconcile. Workers only claim inside Run, which starts
	// after this, so a claim stamped earlier belongs to a previous run whose worker is gone.
	bootMillis int64
}

// New returns a Service. Call Run to start generating.
func New(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Settings == nil {
		return nil, errors.New("clip: a store and settings are required")
	}
	if opts.Maintenance == nil {
		return nil, errors.New("clip: a maintenance lock is required")
	}
	publisher := opts.Publisher
	if publisher == nil {
		publisher = noPublisher{}
	}
	s := &Service{
		store:      opts.Store,
		settings:   opts.Settings,
		publisher:  publisher,
		clock:      opts.Clock,
		log:        opts.Logger,
		clipper:    NewClipper(opts.FFmpeg, opts.Job, opts.Logger),
		lock:       opts.Maintenance,
		queue:      make(chan int64, queueCapacity),
		bootMillis: opts.Clock.WallMillis(),
	}
	s.dispatch = s.enqueue
	return s, nil
}

// CreateManual records a clip of [startS, endS] seconds into a match's recording, with an optional
// label, and queues it. A *ValidationError is a request to refuse with its message.
func (s *Service) CreateManual(ctx context.Context, parentMatchID int64, startS, endS float64, label string) (int64, error) {
	return s.create(ctx, parentMatchID, startS, endS, "manual", "", label)
}

// CreateAuto is CreateManual for a clip the app decided on, such as a rampage.
func (s *Service) CreateAuto(ctx context.Context, parentMatchID int64, startS, endS float64, triggerReason string) (int64, error) {
	return s.create(ctx, parentMatchID, startS, endS, "auto", triggerReason, "")
}

func (s *Service) create(ctx context.Context, parentMatchID int64, startS, endS float64, kind, triggerReason, label string) (int64, error) {
	match, err := s.store.FindMatch(ctx, parentMatchID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, &ValidationError{Message: fmt.Sprintf("Cannot create clip: no match %d", parentMatchID), err: ErrNoMatch}
	}
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(match.VideoPath) == "" {
		return 0, invalid("Cannot create clip: match %d has no recorded video", parentMatchID)
	}
	// Before the clamping: NaN passes the empty-range check and would reach ffmpeg as "NaN".
	if !isFinite(startS) || !isFinite(endS) {
		return 0, invalid("Cannot create clip: non-finite range [%s, %s] for match %d", javaDouble(startS), javaDouble(endS), parentMatchID)
	}
	if n := len(utf16.Encode([]rune(label))); n > maxLabelChars {
		return 0, invalid("Cannot create clip: label exceeds %d chars (%d) for match %d", maxLabelChars, n, parentMatchID)
	}

	// The upper bound isn't clamped to the match duration: offsets are in the video's timebase, and
	// enrichment overwrites duration_s with the shorter in-game length, so a clamp would cut short or
	// refuse a clip of the end of the game. ffmpeg stops cleanly at the end of the file.
	lower := math.Max(0, math.Min(startS, endS))
	upper := math.Max(startS, endS)
	if upper <= lower {
		return 0, invalid("Cannot create clip: empty range [%s, %s] for match %d", javaDouble(startS), javaDouble(endS), parentMatchID)
	}
	if upper-lower > maxClipSeconds {
		return 0, invalid("Cannot create clip: range %ss exceeds max %ss for match %d",
			javaDouble(upper-lower), javaDouble(maxClipSeconds), parentMatchID)
	}

	id, err := s.store.InsertClip(ctx, store.NewClip{
		ParentMatchID: parentMatchID,
		Kind:          kind,
		TriggerReason: triggerReason,
		StartOffsetS:  lower,
		EndOffsetS:    upper,
		Label:         label,
		Status:        "pending",
		CreatedAt:     s.clock.WallMillis(),
	})
	if err != nil {
		return 0, err
	}
	if row, err := s.store.FindClip(ctx, id); err == nil {
		s.publisher.Publish("clip.created", ToRow(row))
	}
	if !s.dispatch(id) {
		s.log.Debug("clip: queue full, left pending for the sweep", "clip", id)
	}
	return id, nil
}

func (s *Service) enqueue(id int64) bool {
	select {
	case s.queue <- id:
		return true
	default:
		return false
	}
}

// generate renders one clip. The cut reads the parent recording, so it runs under the maintenance
// lock and re-reads the recording's path there, since it may have moved or gone since the row was
// made. The thumbnail and the final write touch only the clip's own files and run outside it.
func (s *Service) generate(ctx context.Context, clipID int64) {
	// Writes go through even while shutting down, so a finished clip is still recorded.
	db := context.WithoutCancel(ctx)

	clip, err := s.store.FindClip(db, clipID)
	if err != nil {
		s.log.Warn("clip: could not read the clip to generate", "clip", clipID, "err", err)
		return
	}
	parentMatchID := clip.ParentMatchID

	// The claim stamp anchors the stale cutoff on when this render began, not on insert time.
	claimedAt := s.clock.WallMillis()
	won, err := s.store.ClaimClipForGeneration(db, clipID, claimedAt)
	if err != nil {
		s.log.Warn("clip: could not claim the clip", "clip", clipID, "err", err)
		return
	}
	if !won {
		s.log.Debug("clip: not claimable, already taken, finished or removed", "clip", clipID)
		return
	}
	s.publisher.Publish("clip.progress", map[string]any{"clipId": clipID, "parentMatchId": parentMatchID, "percent": 0})

	// A row that bypassed create's checks would hand ffmpeg a zero or negative duration.
	if clip.EndOffsetS <= clip.StartOffsetS {
		s.failClip(db, clipID, parentMatchID, fmt.Sprintf("degenerate clip range [%s, %s]",
			javaDouble(clip.StartOffsetS), javaDouble(clip.EndOffsetS)))
		return
	}

	videoDir := s.settings.Get().VideoDir
	duration := clip.EndOffsetS - clip.StartOffsetS
	result, ok := s.cut(ctx, db, clip, claimedAt, videoDir, duration)
	if !ok {
		return
	}

	// The thumbnail comes from the clip itself, so its seek is relative to the clip. A thumbnail
	// failure never fails the clip.
	thumbPath := ""
	thumbDir := filepath.Join(videoDir, "clips", "thumbs")
	thumbOut := filepath.Join(thumbDir, fmt.Sprintf("%d-clip-%d.jpg", parentMatchID, clipID))
	if err := os.MkdirAll(thumbDir, 0o755); err != nil {
		s.log.Warn("clip: could not create the thumbnail folder", "clip", clipID, "err", err)
	} else if thumb, err := s.clipper.Thumbnail(ctx, result.Output, duration/2, thumbOut); err != nil {
		s.log.Warn("clip: thumbnail failed", "clip", clipID, "match", parentMatchID, "err", err)
		s.deleteQuietly(thumbOut)
	} else {
		thumbPath = thumb
	}

	size := result.SizeBytes
	updated, err := s.store.UpdateClipStatusIfGenerating(db, clipID, "ready", result.Output, &size, thumbPath, "")
	if err != nil {
		s.log.Warn("clip: could not record the finished clip", "clip", clipID, "match", parentMatchID, "err", err)
		s.deleteOutputs(result.Output, thumbPath)
		s.failClip(db, clipID, parentMatchID, err.Error())
		return
	}
	if updated == 0 {
		// Deleted by the user, or re-pended and taken by another worker while this one cut.
		s.log.Info("clip: no longer generating, discarding its output", "clip", clipID, "match", parentMatchID, "output", result.Output)
		s.deleteOutputs(result.Output, thumbPath)
		return
	}
	s.log.Info("clip: generated", "clip", clipID, "match", parentMatchID, "output", result.Output, "bytes", result.SizeBytes)
	s.publisher.Publish("clip.ready", readyPayload(clipID, parentMatchID, "ready", result.Output))
}

// cut runs the part of generate that reads the parent recording. It reports false when generate
// should stop, having already settled the row.
func (s *Service) cut(ctx, db context.Context, clip store.Clip, claimedAt int64, videoDir string, duration float64) (ClipResult, bool) {
	clipID, parentMatchID := clip.ID, clip.ParentMatchID
	s.lock.Lock()
	defer s.lock.Unlock()

	// The lock wait has no bound, and an archive pass can outlast the stale cutoff, so the sweep may
	// have re-pended the row and another worker claimed it meanwhile. Moving the stamp only if it is
	// still ours proves the claim and restarts the stale clock at the cut. Cutting without the claim
	// would race the new owner on the same file, and the loser's cleanup would delete the winner's.
	owned, err := s.store.TouchClipGenerationStarted(db, clipID, claimedAt, s.clock.WallMillis())
	if err != nil {
		s.failClip(db, clipID, parentMatchID, err.Error())
		return ClipResult{}, false
	}
	if !owned {
		s.log.Info("clip: claim lost while waiting for the maintenance lock, not cutting", "clip", clipID, "match", parentMatchID)
		return ClipResult{}, false
	}

	match, err := s.store.FindMatch(db, parentMatchID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.failClip(db, clipID, parentMatchID, err.Error())
		return ClipResult{}, false
	}
	if strings.TrimSpace(match.VideoPath) == "" {
		s.failClip(db, clipID, parentMatchID, fmt.Sprintf("parent match %d no longer has a video on disk", parentMatchID))
		return ClipResult{}, false
	}
	source := match.VideoPath
	if info, err := os.Stat(source); err != nil || !info.Mode().IsRegular() {
		s.failClip(db, clipID, parentMatchID, "parent video missing on disk: "+source)
		return ClipResult{}, false
	}

	outDir := filepath.Join(videoDir, "clips")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		s.log.Warn("clip: could not create the clips folder", "clip", clipID, "err", err)
		s.failClip(db, clipID, parentMatchID, err.Error())
		return ClipResult{}, false
	}
	out := filepath.Join(outDir, fmt.Sprintf("%d-clip-%d.mp4", parentMatchID, clipID))
	result, err := s.clipper.Clip(ctx, source, clip.StartOffsetS, duration, out)
	if err != nil {
		// The cut may have left part of a file.
		s.deleteQuietly(out)
		if ctx.Err() != nil {
			// Shutting down. The row stays generating and the next launch's reconcile re-pends it.
			s.log.Info("clip: cut interrupted by shutdown, it resumes at next launch", "clip", clipID)
			return ClipResult{}, false
		}
		s.log.Warn("clip: generation failed", "clip", clipID, "match", parentMatchID, "err", err)
		s.failClip(db, clipID, parentMatchID, err.Error())
		return ClipResult{}, false
	}
	return result, true
}

// failClip marks a clip failed, if this worker still owns it. A failed write is logged and dropped:
// the row stays generating and the sweep re-pends it once stale.
func (s *Service) failClip(db context.Context, clipID, parentMatchID int64, reason string) {
	updated, err := s.store.UpdateClipStatusIfGenerating(db, clipID, "failed", "", nil, "", reason)
	if err != nil {
		s.log.Warn("clip: could not mark the clip failed, the sweep re-pends it once stale", "clip", clipID, "match", parentMatchID, "err", err)
		return
	}
	if updated == 0 {
		s.log.Info("clip: no longer generating, not marking it failed", "clip", clipID, "match", parentMatchID)
		return
	}
	s.publisher.Publish("clip.ready", readyPayload(clipID, parentMatchID, "failed", ""))
}

func (s *Service) deleteOutputs(video, thumb string) {
	s.deleteQuietly(video)
	s.deleteQuietly(thumb)
}

func (s *Service) deleteQuietly(path string) {
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("clip: could not delete an orphaned clip file", "path", path, "err", err)
	}
}

func readyPayload(clipID, parentMatchID int64, status, videoPath string) map[string]any {
	var path any
	if videoPath != "" {
		path = videoPath
	}
	return map[string]any{"clipId": clipID, "parentMatchId": parentMatchID, "status": status, "videoPath": path}
}

// Row is a clip as the renderer reads it, the payload of clip.created.
type Row struct {
	ID            int64   `json:"id"`
	ParentMatchID int64   `json:"parentMatchId"`
	Kind          string  `json:"kind"`
	TriggerReason *string `json:"triggerReason"`
	StartOffsetS  float64 `json:"startOffsetS"`
	EndOffsetS    float64 `json:"endOffsetS"`
	Label         *string `json:"label"`
	VideoPath     *string `json:"videoPath"`
	ThumbPath     *string `json:"thumbPath"`
	FileSizeBytes *int64  `json:"fileSizeBytes"`
	Status        string  `json:"status"`
	Error         *string `json:"error"`
	CreatedAt     int64   `json:"createdAt"`
	Starred       bool    `json:"starred"`
}

// ToRow turns a stored clip into its Row, blanks becoming null.
func ToRow(c store.Clip) Row {
	return Row{
		ID:            c.ID,
		ParentMatchID: c.ParentMatchID,
		Kind:          c.Kind,
		TriggerReason: nullable(c.TriggerReason),
		StartOffsetS:  c.StartOffsetS,
		EndOffsetS:    c.EndOffsetS,
		Label:         nullable(c.Label),
		VideoPath:     nullable(c.VideoPath),
		ThumbPath:     nullable(c.ThumbPath),
		FileSizeBytes: c.FileSizeBytes,
		Status:        c.Status,
		Error:         nullable(c.Error),
		CreatedAt:     c.CreatedAt,
		Starred:       c.Starred,
	}
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

// javaDouble prints a number the way the 0.1.x messages did, so 30 reads "30.0".
func javaDouble(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, 1):
		return "Infinity"
	case math.IsInf(v, -1):
		return "-Infinity"
	case v == math.Trunc(v) && math.Abs(v) < 1e7:
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}
