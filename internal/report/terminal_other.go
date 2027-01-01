//go:build !darwin && !linux && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package report

import "os"

// Keep output plain on systems without a terminal probe.
func isTerminal(*os.File) bool { return false }

// enableColor reports whether f is a terminal. Nothing to switch on or put
// back on this system, so the returned function does nothing.
func enableColor(f *os.File) (bool, func()) { return isTerminal(f), func() {} }
