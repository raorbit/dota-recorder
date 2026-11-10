package shell

import "testing"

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
