//go:build !linux

package engram

import "syscall"

// procSysProcAttr isolates the MCP subprocess in its own process group on
// platforms without Pdeathsig, so teardown still signals the whole group.
func procSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
