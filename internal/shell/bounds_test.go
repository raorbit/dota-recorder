package shell

import "testing"

func TestNormalBounds(t *testing.T) {
	// A primary display with the taskbar along its left edge, and a second display to its right with
	// no taskbar, so its work area is the whole display.
	primary, primaryWork := rect{0, 0, 1920, 1080}, rect{48, 0, 1872, 1080}
	second := rect{1920, 0, 2560, 1440}
	cases := []struct {
		name          string
		p             placement
		want          rect
		wantMaximised bool
	}{
		{
			"a window in its normal state is where it is",
			placement{showCmd: swShowNormal, normal: rect{0, 0, 900, 600}, current: rect{2100, 200, 1280, 820}, monitor: second, work: second},
			rect{2100, 200, 1280, 820}, false,
		},
		{
			"a window snapped to a side stays where it was snapped",
			placement{showCmd: swShowNormal, normal: rect{300, 200, 1280, 820}, current: rect{1920, 0, 1280, 1440}, monitor: second, work: second},
			rect{1920, 0, 1280, 1440}, false,
		},
		{
			"a window maximised on the second display goes back to its place there",
			placement{showCmd: swShowMaximized, normal: rect{2100, 200, 1280, 820}, current: rect{1912, -8, 2576, 1456}, monitor: second, work: second},
			rect{2100, 200, 1280, 820}, true,
		},
		{
			"workspace coordinates are moved out by the taskbar beside them",
			placement{showCmd: swShowMaximized, normal: rect{52, 100, 1280, 820}, current: rect{40, -8, 1888, 1096}, monitor: primary, work: primaryWork},
			rect{100, 100, 1280, 820}, true,
		},
		{
			"a minimised window that was maximised comes back maximised",
			placement{showCmd: swShowMinimized, flags: wpfRestoreToMaximized, normal: rect{2100, 200, 1280, 820}, current: rect{-32000, -32000, 160, 28}, monitor: second, work: second},
			rect{2100, 200, 1280, 820}, true,
		},
		{
			"a minimised window that wasn't comes back to its place",
			placement{showCmd: swShowMinimized, normal: rect{2100, 200, 1280, 820}, current: rect{-32000, -32000, 160, 28}, monitor: second, work: second},
			rect{2100, 200, 1280, 820}, false,
		},
	}
	for _, tc := range cases {
		got, maximised := normalBounds(tc.p)
		if got != tc.want || maximised != tc.wantMaximised {
			t.Errorf("%s: got %v maximised=%v, want %v maximised=%v", tc.name, got, maximised, tc.want, tc.wantMaximised)
		}
	}
}

func TestRestorableBounds(t *testing.T) {
	primary := rect{X: 0, Y: 0, Width: 1920, Height: 1040}
	second := rect{X: 1920, Y: 0, Width: 2560, Height: 1400}
	cases := []struct {
		name      string
		saved     *rect
		workAreas []rect
		want      bool
	}{
		{"bounds that sit on the display", &rect{100, 100, 1280, 820}, []rect{primary}, true},
		{"bounds that merely spill off an edge", &rect{1200, 600, 1280, 820}, []rect{primary}, true},
		{"bounds on a second display", &rect{2200, 100, 1280, 820}, []rect{primary, second}, true},
		{"bounds left on a display that is gone", &rect{2200, 100, 1280, 820}, []rect{primary}, false},
		{"a sliver too thin to grab", &rect{1870, 100, 1280, 820}, []rect{primary}, false},
		{"exactly the minimum in both directions", &rect{1820, 940, 1280, 820}, []rect{primary}, true},
		{"nothing remembered", nil, []rect{primary}, false},
		{"no display", &rect{100, 100, 1280, 820}, nil, false},
	}
	for _, tc := range cases {
		got := restorableBounds(tc.saved, tc.workAreas)
		if tc.want && got != tc.saved {
			t.Errorf("%s: got %v, want the saved bounds back", tc.name, got)
		}
		if !tc.want && got != nil {
			t.Errorf("%s: got %v, want nil so the defaults apply", tc.name, got)
		}
	}
}

func TestFitSize(t *testing.T) {
	cases := []struct {
		name                  string
		area                  rect
		wantWidth, wantHeight int
	}{
		{"a display with room to spare", rect{Width: 2560, Height: 1400}, 1280, 820},
		{"1366x768 at 100 percent", rect{Width: 1366, Height: 728}, 1280, 728},
		{"1920x1080 at 150 percent", rect{Width: 1280, Height: 672}, 1280, 672},
		{"1920x1080 at 200 percent", rect{Width: 960, Height: 492}, 960, 492},
		{"a display Windows hasn't measured", rect{}, 1280, 820},
	}
	for _, tc := range cases {
		width, height := fitSize(1280, 820, tc.area)
		if width != tc.wantWidth || height != tc.wantHeight {
			t.Errorf("%s: got %dx%d, want %dx%d", tc.name, width, height, tc.wantWidth, tc.wantHeight)
		}
	}
}
