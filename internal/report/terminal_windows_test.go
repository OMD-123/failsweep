package report

import "testing"

func TestWindowsColorMode(t *testing.T) {
	for _, tc := range []struct {
		mode    uint32
		want    uint32
		changed bool
	}{
		{0, 0x0004, true},
		{0x0003, 0x0007, true},
		{0x0004, 0x0004, false},
		{0x0007, 0x0007, false},
	} {
		got, changed := colorMode(tc.mode)
		if got != tc.want || changed != tc.changed {
			t.Errorf("mode %#x: got %#x changed=%v, want %#x changed=%v",
				tc.mode, got, changed, tc.want, tc.changed)
		}
	}
}
