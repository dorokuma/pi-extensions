//go:build linux || darwin || freebsd || netbsd || openbsd

package rpivaskuserquestion

import (
	"os"
	"syscall"
	"unsafe"
)

// isTerminalFile reports whether f refers to an interactive TTY device.
func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(ioctlReadTermios), uintptr(unsafe.Pointer(&termios)))
	return errno == 0
}
