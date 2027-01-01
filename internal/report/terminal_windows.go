package report

import (
	"os"
	"sync"
	"syscall"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	setConsoleMode   = kernel32.NewProc("SetConsoleMode")
)

const enableVirtualTerminalProcessing = 0x0004

// colorMode returns the console mode with color codes switched on, and
// whether that changes anything.
func colorMode(mode uint32) (uint32, bool) {
	if mode&enableVirtualTerminalProcessing != 0 {
		return mode, false
	}
	return mode | enableVirtualTerminalProcessing, true
}

// enableColor reports whether f is a console that can show color, switching
// color codes on first if the console has them off (a plain cmd or
// PowerShell window). The returned function puts the old mode back; call it
// when the program ends. It does nothing if nothing was changed.
func enableColor(f *os.File) (bool, func()) {
	fd, err := f.SyscallConn()
	if err != nil {
		return false, func() {}
	}
	var color bool
	var restore func()
	err = fd.Control(func(n uintptr) {
		handle := syscall.Handle(n)
		var mode uint32
		if syscall.GetConsoleMode(handle, &mode) != nil {
			return // not a console: a file or a pipe
		}
		newMode, changed := colorMode(mode)
		if !changed {
			color = true
			return
		}
		if r, _, _ := setConsoleMode.Call(n, uintptr(newMode)); r == 0 {
			return // could not switch it on: stay plain, as before
		}
		color = true
		var once sync.Once
		restore = func() {
			once.Do(func() { setConsoleMode.Call(n, uintptr(mode)) })
		}
	})
	if err != nil || !color {
		return false, func() {}
	}
	if restore == nil {
		restore = func() {}
	}
	return true, restore
}
