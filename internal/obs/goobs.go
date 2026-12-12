package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/andreykaipov/goobs"
	"github.com/andreykaipov/goobs/api/events"
	"github.com/andreykaipov/goobs/api/events/subscriptions"
	"github.com/andreykaipov/goobs/api/requests/general"
	"github.com/andreykaipov/goobs/api/requests/inputs"
	"github.com/andreykaipov/goobs/api/requests/record"
	"github.com/andreykaipov/goobs/api/requests/sceneitems"
	"github.com/andreykaipov/goobs/api/requests/scenes"
	"github.com/andreykaipov/goobs/api/requests/sources"
	"github.com/andreykaipov/goobs/api/typedefs"
	"github.com/gorilla/websocket"
)

const (
	// libraryResponseTimeout is goobs's own limit on a request. It sits above every per-call budget,
	// so a request that merely overruns its caller's budget is left to finish.
	libraryResponseTimeout = 8 * time.Second

	connectTimeout   = 5 * time.Second
	handshakeTimeout = 3 * time.Second
)

// session is one goobs connection, with a guard around what goobs can't survive.
//
// goobs reads responses off an unbuffered channel. After one of its requests times out, a late
// response has no reader, so its read loop blocks on that send forever, and with it every later
// request and even Disconnect, which needs the mutex the stuck request holds. The Java client this
// replaces matched responses by id and shrugged. So:
//
//   - One request is in flight at a time, and a request that can't get its turn within its budget
//     fails rather than queueing inside the library.
//   - A caller's budget is enforced here, and the library's much longer one only fires for a request
//     OBS truly isn't answering.
//   - When the library's timeout does fire the session is over: it's closed and the next connect
//     starts a new one, so a late response never meets a reader that's gone.
//   - The raw socket is watched, because goobs reports a dropped connection only after any in-flight
//     request has run out its timeout.
type session struct {
	client *goobs.Client
	log    *slog.Logger

	gate     chan struct{}
	lost     chan struct{}
	lostOnce sync.Once
	onLost   func()

	connMu sync.Mutex
	conn   net.Conn
}

// watchedConn reports the first read failure, which is how a dropped connection shows up.
type watchedConn struct {
	net.Conn
	onFailure func()
}

func (c *watchedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		c.onFailure()
	}
	return n, err
}

func dialGoobs(cfg connectConfig, responseTimeout time.Duration, logger *slog.Logger) (client, error) {
	s := &session{
		log:    logger,
		gate:   make(chan struct{}, 1),
		lost:   make(chan struct{}),
		onLost: cfg.OnLost,
	}
	dialer := &websocket.Dialer{
		HandshakeTimeout: handshakeTimeout,
		NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			s.connMu.Lock()
			s.conn = conn
			s.connMu.Unlock()
			return &watchedConn{Conn: conn, onFailure: s.markLost}, nil
		},
	}

	type result struct {
		client *goobs.Client
		err    error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if failure := recover(); failure != nil {
				logger.Error("obs: connecting panicked, carrying on", "panic", failure, "stack", string(debug.Stack()))
				done <- result{nil, fmt.Errorf("connect to OBS panicked: %v", failure)}
			}
		}()
		c, err := goobs.New(cfg.Address,
			goobs.WithPassword(cfg.Password),
			goobs.WithDialer(dialer),
			goobs.WithResponseTimeoutDuration(responseTimeout),
			goobs.WithEventSubscriptions(subscriptions.Outputs),
			goobs.WithLogger(libraryLogger{logger}),
		)
		done <- result{c, err}
	}()

	timer := time.NewTimer(connectTimeout)
	defer timer.Stop()
	select {
	case r := <-done:
		if r.err != nil {
			s.closeConn()
			return nil, r.err
		}
		s.client = r.client
	case <-timer.C:
		s.closeConn()
		goRecovered(logger, "closing a connection that came up late", func() {
			if r := <-done; r.client != nil {
				r.client.Disconnect()
			}
		})
		return nil, fmt.Errorf("connect to OBS: %w", errTimeout)
	}

	go func() {
		// A panic in the library's own event loop leaves nothing reading this session's events, so it's
		// dropped and the next connect starts over with a session that has.
		defer func() {
			if failure := recover(); failure != nil {
				logger.Error("obs: the event loop panicked, dropping the connection", "panic", failure, "stack", string(debug.Stack()))
				s.markLost()
				s.closeConn()
			}
		}()
		s.client.Listen(func(event any) {
			if changed, ok := event.(*events.RecordStateChanged); ok && cfg.OnRecordState != nil {
				s.deliverRecordState(cfg.OnRecordState, changed.OutputState, changed.OutputPath)
			}
		})
	}()
	return s, nil
}

// deliverRecordState hands one event on. One that panics is skipped, so the events after it still
// arrive: losing one costs at most a bounded wait, while losing the loop loses every later start.
func (s *session) deliverRecordState(handle func(outputState, outputPath string), outputState, outputPath string) {
	defer logPanic(s.log, "handling a record state event")
	handle(outputState, outputPath)
}

// libraryLogger keeps goobs's chatter at debug.
type libraryLogger struct{ log *slog.Logger }

func (l libraryLogger) Printf(format string, args ...any) {
	l.log.Debug("obs: goobs: " + fmt.Sprintf(format, args...))
}

func (s *session) markLost() {
	s.lostOnce.Do(func() {
		close(s.lost)
		if s.onLost != nil {
			goRecovered(s.log, "reporting a lost connection", s.onLost)
		}
	})
}

func (s *session) closeConn() {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.conn != nil {
		s.conn.Close()
	}
}

// Close tears the session down without waiting: goobs's Disconnect can block behind a request still
// in flight.
func (s *session) Close() {
	s.markLost()
	s.closeConn()
	if s.client != nil {
		goRecovered(s.log, "disconnecting", func() { s.client.Disconnect() })
	}
}

// poisoned reports errors after which the library's request pipeline can no longer be trusted.
func poisoned(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return strings.Contains(text, "timeout waiting for response") || strings.Contains(text, "mismatched ID")
}

var rejectedPattern = regexp.MustCompile(`^request \w+: \w+ \(\d+\)`)

// classify gives goobs's text errors the shape the rest of the package reads.
func classify(err error) error {
	switch {
	case err == nil:
		return nil
	case strings.Contains(err.Error(), "timeout waiting for response"):
		return errTimeout
	case rejectedPattern.MatchString(err.Error()):
		return &rejectedError{message: err.Error()}
	}
	return err
}

// call runs one library request under the session's guard.
func call[T any](s *session, timeout time.Duration, request func() (T, error)) (T, error) {
	var zero T
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	// A request that has to wait its turn may run out of budget before OBS ever sees it, or with too
	// little left for OBS to answer, and its timeout must say so rather than read as OBS's silence.
	queued := false
	select {
	case s.gate <- struct{}{}:
	default:
		queued = true
		select {
		case s.gate <- struct{}{}:
		case <-timer.C:
			return zero, errQueued
		case <-s.lost:
			return zero, errConnectionLost
		}
	}

	type outcome struct {
		value T
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		var result outcome
		// The gate is released before the caller hears, so a request it sends straight after this one
		// never finds the gate still held and reads as one that had to wait its turn.
		defer func() {
			<-s.gate
			done <- result
		}()
		// A request that panicked may have left the library mid-request, so the session is dropped as
		// for one that outlived the library's timeout, and the caller gets an error rather than the app
		// ending. The gate is released either way.
		defer func() {
			if failure := recover(); failure != nil {
				s.log.Error("obs: a request panicked, dropping the connection", "panic", failure, "stack", string(debug.Stack()))
				s.markLost()
				s.closeConn()
				result = outcome{zero, fmt.Errorf("OBS request panicked: %v", failure)}
			}
		}()
		value, err := request()
		if poisoned(err) {
			s.log.Warn("obs: a request outlived the library's timeout, dropping the connection", "err", err)
			s.markLost()
			s.closeConn()
		}
		result = outcome{value, err}
	}()

	select {
	case result := <-done:
		return result.value, classify(result.err)
	case <-timer.C:
		if queued {
			return zero, errQueued
		}
		return zero, errTimeout
	case <-s.lost:
		return zero, errConnectionLost
	}
}

func (s *session) GetVersion(timeout time.Duration) (versionInfo, error) {
	resp, err := call(s, timeout, func() (*general.GetVersionResponse, error) {
		return s.client.General.GetVersion()
	})
	if err != nil {
		return versionInfo{}, err
	}
	return versionInfo{
		RPCVersion:       int(resp.RpcVersion),
		OBSVersion:       resp.ObsVersion,
		WebSocketVersion: resp.ObsWebSocketVersion,
	}, nil
}

func (s *session) GetCurrentProgramScene(timeout time.Duration) (string, error) {
	resp, err := call(s, timeout, func() (*scenes.GetCurrentProgramSceneResponse, error) {
		return s.client.Scenes.GetCurrentProgramScene()
	})
	if err != nil {
		return "", err
	}
	return resp.CurrentProgramSceneName, nil
}

func (s *session) GetSceneList(timeout time.Duration) ([]string, error) {
	resp, err := call(s, timeout, func() (*scenes.GetSceneListResponse, error) {
		return s.client.Scenes.GetSceneList()
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(resp.Scenes))
	for _, scene := range resp.Scenes {
		names = append(names, scene.SceneName)
	}
	return names, nil
}

func (s *session) CreateScene(name string, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*scenes.CreateSceneResponse, error) {
		return s.client.Scenes.CreateScene(scenes.NewCreateSceneParams().WithSceneName(name))
	})
	return err
}

func (s *session) SetCurrentProgramScene(name string, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*scenes.SetCurrentProgramSceneResponse, error) {
		return s.client.Scenes.SetCurrentProgramScene(scenes.NewSetCurrentProgramSceneParams().WithSceneName(name))
	})
	return err
}

func (s *session) GetInputList(timeout time.Duration) ([]inputInfo, error) {
	resp, err := call(s, timeout, func() (*inputs.GetInputListResponse, error) {
		return s.client.Inputs.GetInputList()
	})
	if err != nil {
		return nil, err
	}
	out := make([]inputInfo, 0, len(resp.Inputs))
	for _, input := range resp.Inputs {
		out = append(out, inputInfo{Name: input.InputName, Kind: input.InputKind})
	}
	return out, nil
}

func (s *session) CreateInput(scene, name, kind string, settings map[string]any, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*inputs.CreateInputResponse, error) {
		return s.client.Inputs.CreateInput(inputs.NewCreateInputParams().
			WithSceneName(scene).
			WithInputName(name).
			WithInputKind(kind).
			WithInputSettings(settings).
			WithSceneItemEnabled(true))
	})
	return err
}

func (s *session) CreateHiddenInput(scene, name, kind string, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*inputs.CreateInputResponse, error) {
		return s.client.Inputs.CreateInput(inputs.NewCreateInputParams().
			WithSceneName(scene).
			WithInputName(name).
			WithInputKind(kind).
			WithInputSettings(map[string]any{}).
			WithSceneItemEnabled(false))
	})
	return err
}

func (s *session) GetInputPropertyItems(input, property string, timeout time.Duration) ([]propertyItem, error) {
	resp, err := call(s, timeout, func() (*inputs.GetInputPropertiesListPropertyItemsResponse, error) {
		return s.client.Inputs.GetInputPropertiesListPropertyItems(inputs.NewGetInputPropertiesListPropertyItemsParams().
			WithInputName(input).
			WithPropertyName(property))
	})
	if err != nil {
		return nil, err
	}
	out := make([]propertyItem, 0, len(resp.PropertyItems))
	for _, item := range resp.PropertyItems {
		if item == nil {
			continue
		}
		// Device ids and window strings arrive as strings. Anything else is spelled out, so an odd
		// property can't panic the settings page's request.
		value, ok := item.ItemValue.(string)
		if !ok && item.ItemValue != nil {
			value = fmt.Sprint(item.ItemValue)
		}
		out = append(out, propertyItem{Name: item.ItemName, Value: value})
	}
	return out, nil
}

func (s *session) RemoveInput(name string, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*inputs.RemoveInputResponse, error) {
		return s.client.Inputs.RemoveInput(inputs.NewRemoveInputParams().WithInputName(name))
	})
	return err
}

func (s *session) SetInputSettings(name string, settings map[string]any, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*inputs.SetInputSettingsResponse, error) {
		return s.client.Inputs.SetInputSettings(inputs.NewSetInputSettingsParams().
			WithInputName(name).
			WithInputSettings(settings).
			WithOverlay(true))
	})
	return err
}

func (s *session) SetInputVolume(name string, multiplier float64, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*inputs.SetInputVolumeResponse, error) {
		return s.client.Inputs.SetInputVolume(inputs.NewSetInputVolumeParams().
			WithInputName(name).
			WithInputVolumeMul(multiplier))
	})
	return err
}

func (s *session) SetInputMute(name string, muted bool, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*inputs.SetInputMuteResponse, error) {
		return s.client.Inputs.SetInputMute(inputs.NewSetInputMuteParams().
			WithInputName(name).
			WithInputMuted(muted))
	})
	return err
}

func (s *session) GetInputMute(name string, timeout time.Duration) (bool, error) {
	resp, err := call(s, timeout, func() (*inputs.GetInputMuteResponse, error) {
		return s.client.Inputs.GetInputMute(inputs.NewGetInputMuteParams().WithInputName(name))
	})
	if err != nil {
		return false, err
	}
	return resp.InputMuted, nil
}

func (s *session) GetSceneItemID(scene, source string, timeout time.Duration) (int, error) {
	resp, err := call(s, timeout, func() (*sceneitems.GetSceneItemIdResponse, error) {
		return s.client.SceneItems.GetSceneItemId(sceneitems.NewGetSceneItemIdParams().
			WithSceneName(scene).
			WithSourceName(source))
	})
	if err != nil {
		return 0, err
	}
	return resp.SceneItemId, nil
}

// FitSceneItemToCanvas has to send a scale of 1. The library's transform type sends every field, and
// a scale of 0 multiplies into OBS's bounds calculation and comes out as NaN. With bounds set, OBS
// derives the real scale itself.
func (s *session) FitSceneItemToCanvas(scene string, itemID int, fit canvasFit, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*sceneitems.SetSceneItemTransformResponse, error) {
		return s.client.SceneItems.SetSceneItemTransform(sceneitems.NewSetSceneItemTransformParams().
			WithSceneName(scene).
			WithSceneItemId(itemID).
			WithSceneItemTransform(&typedefs.SceneItemTransform{
				Alignment:       alignTopLeft,
				BoundsAlignment: alignCenter,
				BoundsType:      boundsScaleInner,
				BoundsWidth:     fit.BoundsWidth,
				BoundsHeight:    fit.BoundsHeight,
				ScaleX:          1,
				ScaleY:          1,
			}))
	})
	return err
}

func (s *session) StartRecord(timeout time.Duration) error {
	_, err := call(s, timeout, func() (*record.StartRecordResponse, error) {
		return s.client.Record.StartRecord()
	})
	return err
}

func (s *session) StopRecord(timeout time.Duration) (string, error) {
	resp, err := call(s, timeout, func() (*record.StopRecordResponse, error) {
		return s.client.Record.StopRecord()
	})
	if err != nil {
		return "", err
	}
	return resp.OutputPath, nil
}

func (s *session) GetRecordStatus(timeout time.Duration) (recordStatus, error) {
	resp, err := call(s, timeout, func() (*record.GetRecordStatusResponse, error) {
		return s.client.Record.GetRecordStatus()
	})
	if err != nil {
		return recordStatus{}, err
	}
	return recordStatus{
		Active:     resp.OutputActive,
		Paused:     resp.OutputPaused,
		DurationMs: int64(resp.OutputDuration),
		Bytes:      int64(resp.OutputBytes),
	}, nil
}

func (s *session) GetSourceScreenshot(source, format string, width, height int, timeout time.Duration) (string, error) {
	resp, err := call(s, timeout, func() (*sources.GetSourceScreenshotResponse, error) {
		return s.client.Sources.GetSourceScreenshot(sources.NewGetSourceScreenshotParams().
			WithSourceName(source).
			WithImageFormat(format).
			WithImageWidth(float64(width)).
			WithImageHeight(float64(height)).
			WithImageCompressionQuality(-1))
	})
	if err != nil {
		return "", err
	}
	if resp.ImageData == "" {
		return "", errors.New("OBS returned an empty screenshot")
	}
	return resp.ImageData, nil
}

func (s *session) SaveSourceScreenshot(source, format, path string, width, height int, timeout time.Duration) error {
	_, err := call(s, timeout, func() (*sources.SaveSourceScreenshotResponse, error) {
		return s.client.Sources.SaveSourceScreenshot(sources.NewSaveSourceScreenshotParams().
			WithSourceName(source).
			WithImageFormat(format).
			WithImageFilePath(path).
			WithImageWidth(float64(width)).
			WithImageHeight(float64(height)).
			WithImageCompressionQuality(-1))
	})
	return err
}
