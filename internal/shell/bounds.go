package shell

// minVisiblePx is how much of a remembered window has to overlap a display, in both directions, for
// it to be put back there.
const minVisiblePx = 100

// rect is a rectangle on the desktop, in the units Wails positions windows in.
type rect struct {
	X, Y, Width, Height int
}

// overlap returns how far two rectangles overlap in each direction, negative when they don't.
func overlap(a, b rect) (x, y int) {
	x = min(a.X+a.Width, b.X+b.Width) - max(a.X, b.X)
	y = min(a.Y+a.Height, b.Y+b.Height) - max(a.Y, b.Y)
	return x, y
}

// The show states and the flag GetWindowPlacement reports, from WinUser.h.
const (
	swShowNormal          = 1
	swShowMaximized       = 3
	swShowMinimized       = 2
	wpfRestoreToMaximized = 0x2
)

// placement is what Win32 says about a window, all in physical pixels.
type placement struct {
	showCmd, flags uint32
	// normal is the rectangle the window restores to (rcNormalPosition), in workspace coordinates:
	// relative to the work area of the display the window is on, not to that display's corner.
	normal rect
	// current is where the window is now (GetWindowRect), in screen coordinates.
	current rect
	// monitor and work are that display's bounds and work area, in screen coordinates.
	monitor, work rect
}

// normalBounds returns where the window sits when it is neither maximised nor minimised, in physical
// screen pixels, and whether it is maximised or goes back to maximised from the taskbar. A maximised
// or minimised window has to be asked where it restores to; it is somewhere else now. A window in
// its normal state is where it is: one snapped to a side of the screen reports its rectangle from
// before the snap as its normal one, but the snapped place is where the user last saw it. That is
// how Chromium reads a window's restored bounds, which is what 0.1.x saved.
func normalBounds(p placement) (bounds rect, maximised bool) {
	if p.showCmd == swShowNormal {
		return p.current, false
	}
	bounds = p.normal
	bounds.X += p.work.X - p.monitor.X
	bounds.Y += p.work.Y - p.monitor.Y
	maximised = p.showCmd == swShowMaximized || (p.showCmd == swShowMinimized && p.flags&wpfRestoreToMaximized != 0)
	return bounds, maximised
}

// restorableBounds returns where to put the window back: the rectangle it had when it was last
// closed, if enough of it still lands on a display. A window last closed on a monitor that has since
// been unplugged comes back at the default place instead of off-screen.
func restorableBounds(saved *rect, workAreas []rect) *rect {
	if saved == nil {
		return nil
	}
	for _, area := range workAreas {
		if x, y := overlap(*saved, area); x >= minVisiblePx && y >= minVisiblePx {
			return saved
		}
	}
	return nil
}

// fitSize cuts a window's size down to a work area. An area with no size is one Windows hasn't
// reported, and leaves the size alone.
func fitSize(width, height int, area rect) (int, int) {
	if area.Width <= 0 || area.Height <= 0 {
		return width, height
	}
	return min(width, area.Width), min(height, area.Height)
}
