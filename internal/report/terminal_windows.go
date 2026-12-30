package report

import (
	"os"
	"syscall"
)

func isTerminal(f *os.File) bool {
	fd, err := f.SyscallConn()
	if err != nil {
		return false
	}
	var mode uint32
	var terminal bool
	err = fd.Control(func(n uintptr) {
		terminal = syscall.GetConsoleMode(syscall.Handle(n), &mode) == nil
	})
	return err == nil && terminal
}
