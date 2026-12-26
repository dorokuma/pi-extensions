//go:build darwin || freebsd || netbsd || openbsd

package rpivaskuserquestion

import "syscall"

const ioctlReadTermios = syscall.TIOCGETA
