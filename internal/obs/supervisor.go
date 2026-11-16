package obs

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/procs"
)

const (
	defaultHealthTimeout = 30 * time.Second
	stopGracePeriod      = 4 * time.Second
	pollStartDelay       = 200 * time.Millisecond
	pollMaxDelay         = 2 * time.Second
)

// ErrStartAborted means a stop was requested while OBS was launching.
var ErrStartAborted = errors.New("OBS start aborted: a stop was requested during launch")

// process is a started child.
type process interface {
	PID() int
	Kill() error
	Done() <-chan struct{}
	ExitCode() int
}

type spawnFunc func(path string, args []string, dir string, stdout, stderr io.Writer) (process, error)

// jobAssigner ties a process to this one.
type jobAssigner interface {
	Assign(pid int) error
}

// ExitInfo is how a child ended.
type ExitInfo struct {
	Code int
}

// SupervisorOptions configures one OBS launch.
type SupervisorOptions struct {
	Layout        Layout
	Port          int
	Password      string
	Collection    string
	Profile       string
	Scene         string
	HealthTimeout time.Duration
	// Connected reports whether the app has reached OBS over the websocket.
	Connected func() bool
	Job       jobAssigner
	// Log gets each line OBS writes, with secrets masked.
	Log func(string)
	// OnUnexpectedExit runs when OBS exits without a stop request.
	OnUnexpectedExit func(ExitInfo)

	spawn    spawnFunc
	hardKill func(pid int) error
}

// Supervisor runs one OBS process. It launches it from the writable install, waits for the app to
// report it connected rather than sleeping a fixed time, and kills it on stop.
type Supervisor struct {
	opts SupervisorOptions

	mu       sync.Mutex
	child    process
	stopping bool
	stdout   *scrubWriter
	stderr   *scrubWriter
}

// NewSupervisor returns a Supervisor for one launch.
func NewSupervisor(opts SupervisorOptions) *Supervisor {
	if opts.HealthTimeout == 0 {
		opts.HealthTimeout = defaultHealthTimeout
	}
	if opts.spawn == nil {
		opts.spawn = spawnProcess
	}
	if opts.hardKill == nil {
		opts.hardKill = procs.TaskkillTree
	}
	if opts.Log == nil {
		opts.Log = func(string) {}
	}
	return &Supervisor{opts: opts}
}

// launchArgs are OBS's exact portable flags. --portable and --multi keep it self-contained and skip
// the unclean-shutdown dialog, so a killed instance relaunches with no click. The websocket flags must
// match what the app generated, or it could never connect.
func (s *Supervisor) launchArgs() []string {
	return []string{
		"--portable",
		"--multi",
		"--minimize-to-tray",
		"--disable-updater",
		"--disable-missing-files-check",
		"--collection", s.opts.Collection,
		"--profile", s.opts.Profile,
		"--scene", s.opts.Scene,
		"--websocket_port", strconv.Itoa(s.opts.Port),
		"--websocket_password", s.opts.Password,
		"--websocket_ipv4_only",
	}
}

// Start launches OBS and returns once the app reports it connected.
func (s *Supervisor) Start() error {
	exe := s.opts.Layout.OBS64()
	if !isFile(exe) {
		return fmt.Errorf("OBS executable not found: %s", exe)
	}

	child, err := s.spawn(exe)
	if err != nil {
		if !errors.Is(err, ErrStartAborted) {
			s.opts.Log("OBS failed to launch: " + err.Error())
		}
		return err
	}

	return s.waitForOBS(child)
}

// spawn starts the child under the lock, so a stop can't slip in between, and sets the watch on its
// exit. The lock is deferred: the launch recovers from a panic, and a lock left held would hang every
// later look at this supervisor.
func (s *Supervisor) spawn(exe string) (process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return nil, ErrStartAborted
	}
	s.stdout = newScrubWriter(s.opts.Log, s.opts.Password)
	s.stderr = newScrubWriter(s.opts.Log, s.opts.Password)
	child, err := s.opts.spawn(exe, s.launchArgs(), s.opts.Layout.BinDir(), s.stdout, s.stderr)
	if err != nil {
		return nil, err
	}
	s.child = child
	// Watched from the moment it is remembered. The launch recovers from a panic in the steps below,
	// and a child nobody watched would read as running for good once it had exited.
	go s.watchExit(child)
	if s.opts.Job != nil {
		// Tying OBS to this process means the OS reaps it on a hard crash.
		if err := s.opts.Job.Assign(child.PID()); err != nil {
			s.opts.Log("could not tie OBS to this process: " + err.Error())
		}
	}
	return child, nil
}

func (s *Supervisor) watchExit(child process) {
	// A panic here would end the app. Past one, the demand tick still relaunches an OBS that is gone.
	defer func() {
		if failure := recover(); failure != nil {
			s.opts.Log(fmt.Sprintf("watching OBS's exit panicked, carrying on: %v\n%s", failure, debug.Stack()))
		}
	}()
	<-child.Done()

	if !s.release(child) {
		s.opts.Log(fmt.Sprintf("OBS exited unexpectedly (code=%d)", child.ExitCode()))
		if s.opts.OnUnexpectedExit != nil {
			s.opts.OnUnexpectedExit(ExitInfo{Code: child.ExitCode()})
		}
	}
}

// release forgets a child that has exited and reports whether a stop was asked for. The child is
// forgotten before its last output is flushed, and the lock is deferred, so a panic while flushing
// still leaves the supervisor reading as not running rather than wedged.
func (s *Supervisor) release(child process) (stopping bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.child == child {
		s.child = nil
		// A final line written without a newline still reaches the log, masked.
		s.stdout.Flush()
		s.stderr.Flush()
	}
	return s.stopping
}

func (s *Supervisor) waitForOBS(child process) error {
	deadline := time.Now().Add(s.opts.HealthTimeout)
	delay := pollStartDelay
	for time.Now().Before(deadline) {
		s.mu.Lock()
		current := s.child == child
		s.mu.Unlock()
		if !current {
			return errors.New("supervisor superseded before OBS became healthy")
		}
		if s.opts.Connected() {
			return nil
		}
		select {
		case <-time.After(delay):
		case <-child.Done():
		}
		delay = min(delay*3/2, pollMaxDelay)
	}
	return fmt.Errorf("OBS did not connect within %v", s.opts.HealthTimeout)
}

// IsRunning reports an OBS process that hasn't been asked to stop.
func (s *Supervisor) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.child != nil && !s.stopping
}

// Stop ends OBS and waits for it, escalating to a tree kill.
func (s *Supervisor) Stop() {
	s.mu.Lock()
	s.stopping = true
	child := s.child
	s.mu.Unlock()
	if child == nil {
		return
	}

	if err := child.Kill(); err != nil {
		s.opts.Log("could not end OBS: " + err.Error())
	}
	select {
	case <-child.Done():
	case <-time.After(stopGracePeriod):
		if err := s.opts.hardKill(child.PID()); err != nil {
			s.opts.Log("could not force-kill OBS: " + err.Error())
		}
	}
	s.mu.Lock()
	if s.child == child {
		s.child = nil
	}
	s.mu.Unlock()
}

// scrubWriter turns a child's output into complete, masked log lines. OBS echoes --websocket_password
// on startup, the log is durable and often attached to bug reports, and output arrives in arbitrary
// slices, so a secret can straddle two writes. Holding back the partial last line is what closes that
// hole. Each stream needs its own, or interleaved partial lines would splice together.
type scrubWriter struct {
	log     func(string)
	secrets []string

	mu       sync.Mutex
	leftover string
}

func newScrubWriter(log func(string), secrets ...string) *scrubWriter {
	return &scrubWriter{log: log, secrets: secrets}
}

func (w *scrubWriter) scrub(line string) string {
	for _, secret := range w.secrets {
		if secret != "" {
			line = strings.ReplaceAll(line, secret, "***")
		}
	}
	return line
}

var lineBreak = regexp.MustCompile(`\r?\n`)

func (w *scrubWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	parts := lineBreak.Split(w.leftover+string(p), -1)
	w.leftover = parts[len(parts)-1]
	for _, part := range parts[:len(parts)-1] {
		if part != "" {
			w.log(w.scrub(part))
		}
	}
	return len(p), nil
}

// Flush logs a final line written without a newline.
func (w *scrubWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.leftover != "" {
		w.log(w.scrub(w.leftover))
		w.leftover = ""
	}
}

// osProcess is a real child process.
type osProcess struct {
	cmd  *exec.Cmd
	done chan struct{}
	mu   sync.Mutex
	code int
}

func spawnProcess(path string, args []string, dir string, stdout, stderr io.Writer) (process, error) {
	cmd := exec.Command(path, args...)
	cmd.Dir = dir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second // don't wait forever on a pipe a grandchild inherited
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &osProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		err := cmd.Wait()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		p.mu.Lock()
		p.code = code
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

func (p *osProcess) PID() int { return p.cmd.Process.Pid }

func (p *osProcess) Kill() error {
	err := p.cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func (p *osProcess) Done() <-chan struct{} { return p.done }

func (p *osProcess) ExitCode() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.code
}
