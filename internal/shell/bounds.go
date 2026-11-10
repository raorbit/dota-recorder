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
