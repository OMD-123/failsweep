//go:build !darwin && !linux && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package report

import "os"

// Keep output plain on systems without a terminal probe.
func isTerminal(*os.File) bool { return false }
