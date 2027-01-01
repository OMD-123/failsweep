//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package report

import (
	"os"
	"syscall"
	"unsafe"
)

func isTerminal(f *os.File) bool {
	fd, err := f.SyscallConn()
	if err != nil {
		return false
	}
	var size [4]uint16
	var errno syscall.Errno
	err = fd.Control(func(n uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, n, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size)))
	})
	return err == nil && errno == 0
}

// enableColor reports whether f is a terminal. Nothing to switch on or put
// back on this system, so the returned function does nothing.
func enableColor(f *os.File) (bool, func()) { return isTerminal(f), func() {} }
