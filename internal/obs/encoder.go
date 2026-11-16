package obs

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/yusufpapurcu/wmi"
)

// These are OBS Simple-output RecEncoder selector tokens, not the real encoder ids. OBS matches the
// short tokens and resolves each to the actual encoder, and silently falls back to software for
// anything it doesn't recognize, so the advanced ids must not be used here.
const (
	encoderX264  = "x264"
	encoderNVENC = "nvenc"
	encoderAMF   = "amd"
	encoderQSV   = "qsv"

	gpuQueryTimeout = 5 * time.Second
)

// EncoderProbe picks the recording encoder from the installed GPU: a hardware encoder when one exists,
// so recording doesn't take CPU from Dota, with x264 as the universal fallback. It's a vendor heuristic
// over the GPU names, because a true capability check would need OBS running.
//
// Nothing here checks that the pick opens. Two things cover one that doesn't: OBS itself swaps the
// token for x264 at startup when it didn't register that encoder, and ConfigWriter.FallBackToX264
// swaps an auto pick for x264 when OBS did register it but record starts keep failing. That second
// case is real: OBS registers QSV on any Intel GPU, and AMF after creating the encoder without ever
// opening a session, so either can register on a PC whose driver then can't open it.
type EncoderProbe struct {
	gpuNames func() ([]string, error)
	log      *slog.Logger
}

// NewEncoderProbe returns a probe that queries WMI.
func NewEncoderProbe(logger *slog.Logger) *EncoderProbe {
	return &EncoderProbe{gpuNames: queryGPUNames, log: logger}
}

// Detect returns the token for the best available encoder. A failure to list GPUs means x264.
func (p *EncoderProbe) Detect() string {
	names, err := p.gpuNames()
	if err != nil {
		p.log.Warn("obs: GPU enumeration failed, recording with x264", "err", err)
		return encoderX264
	}
	joined := strings.ToLower(strings.Join(names, " | "))
	switch {
	case strings.Contains(joined, "nvidia"):
		return encoderNVENC
	case strings.Contains(joined, "amd"), strings.Contains(joined, "radeon"):
		return encoderAMF
	case strings.Contains(joined, "intel"):
		return encoderQSV
	}
	return encoderX264
}

type win32VideoController struct {
	Name string
}

// queryGPUNames is bounded, so a hung WMI can't hold up startup.
func queryGPUNames() ([]string, error) {
	type result struct {
		names []string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		// The query goes through COM, and a panic in it must cost only the hardware encoder, not the app.
		defer func() {
			if failure := recover(); failure != nil {
				done <- result{nil, fmt.Errorf("the GPU query panicked: %v\n%s", failure, debug.Stack())}
			}
		}()
		var controllers []win32VideoController
		err := wmi.Query("SELECT Name FROM Win32_VideoController", &controllers)
		names := make([]string, 0, len(controllers))
		for _, controller := range controllers {
			names = append(names, controller.Name)
		}
		done <- result{names, err}
	}()

	select {
	case r := <-done:
		if r.err != nil {
			return nil, fmt.Errorf("query Win32_VideoController: %w", r.err)
		}
		return r.names, nil
	case <-time.After(gpuQueryTimeout):
		return nil, errors.New("timed out querying Win32_VideoController")
	}
}
