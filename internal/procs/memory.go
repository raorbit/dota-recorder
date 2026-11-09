// Package procs holds the app's dealings with Windows processes: giving idle memory back, the Job Object
// that ties OBS and ffmpeg to this process, and finding and ending processes by executable.
package procs

import (
	"fmt"
	"runtime/debug"

	"golang.org/x/sys/windows"
)

// ReleaseMemory hands the process's idle memory back to Windows, for use when the app is about to
// sit in the tray. Go returns its freed heap only gradually, and pages the window touched (WebView2's
// client DLLs, the embedded frontend) otherwise stay resident for hours though nothing reads them.
//
// Trimming costs nothing lasting: a page that is needed again faults back in from the standby list.
func ReleaseMemory() error {
	debug.FreeOSMemory()

	// Passing -1 for both limits is the documented request to drop as many pages as possible.
	const asManyAsPossible = ^uintptr(0)
	if err := windows.SetProcessWorkingSetSizeEx(windows.CurrentProcess(), asManyAsPossible, asManyAsPossible, 0); err != nil {
		return fmt.Errorf("trim the working set: %w", err)
	}
	return nil
}
