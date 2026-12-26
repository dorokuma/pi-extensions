//go:build linux

package rpivaskuserquestion

import "syscall"

const ioctlReadTermios = syscall.TCGETS
