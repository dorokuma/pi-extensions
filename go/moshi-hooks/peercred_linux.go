//go:build linux

package moshihooks

import (
	"net"
	"os"
	"syscall"
)

// verifySocketPathOwner verifies that sockPath is a real Unix socket (not a
// symlink) owned by the current effective UID.
func verifySocketPathOwner(sockPath string) bool {
	info, err := os.Lstat(sockPath)
	if err != nil {
		return false
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return st.Uid == uint32(os.Geteuid())
}

// verifyPeerCred checks SO_PEERCRED on a connected Unix socket to confirm the
// peer process runs under the same effective UID as this process.
func verifyPeerCred(conn net.Conn) bool {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return false
	}
	var peerUID uint32
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		ucred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if err != nil {
			credErr = err
			return
		}
		peerUID = ucred.Uid
	}); err != nil || credErr != nil {
		return false
	}
	return peerUID == uint32(os.Geteuid())
}
