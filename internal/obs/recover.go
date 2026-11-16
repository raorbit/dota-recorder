package obs

import (
	"log/slog"
	"runtime/debug"
)

// logPanic is deferred around one unit of a background loop's work. The release build has no console,
// so a panic that escapes a goroutine ends the app, and the OBS it runs, in the middle of a recording.
// Each loop skips the unit that failed, logs it with its stack, and carries on.
func logPanic(log *slog.Logger, what string) {
	if failure := recover(); failure != nil {
		log.Error("obs: "+what+" panicked, carrying on", "panic", failure, "stack", string(debug.Stack()))
	}
}

// goRecovered runs fn on its own goroutine under logPanic.
func goRecovered(log *slog.Logger, what string, fn func()) {
	go func() {
		defer logPanic(log, what)
		fn()
	}()
}
