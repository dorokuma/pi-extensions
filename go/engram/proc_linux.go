//go:build linux

package engram

import "syscall"

// procSysProcAttr isolates the MCP subprocess in its own process group and ties
// its lifetime to the extension host.
//
//   - Setpgid makes the child a group leader, so a teardown can signal the whole
//     group (SIGTERM, then SIGKILL) and no helper it spawned survives.
//   - Pdeathsig asks the kernel for SIGTERM when the parent thread dies, so a
//     crashed pig never leaves an engram server behind. The child is started
//     from a goroutine that pins an OS thread for its whole lifetime (Go
//     #27505), otherwise the signal would fire when that thread is retired.
func procSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}
