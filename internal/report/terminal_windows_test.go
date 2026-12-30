package report

import "testing"

func TestWindowsColorMode(t *testing.T) {
	for _, tc := range []struct {
		mode uint32
		want bool
	}{
		{0, false},
		{0x0003, false},
		{0x0004, true},
		{0x0007, true},
	} {
		if got := supportsColor(tc.mode); got != tc.want {
			t.Errorf("mode %#x: color = %v, want %v", tc.mode, got, tc.want)
		}
	}
}
