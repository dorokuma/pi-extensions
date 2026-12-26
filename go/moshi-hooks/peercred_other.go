//go:build !linux

package moshihooks

import (
	"net"
	"os"
)

func verifySocketPathOwner(sockPath string) bool {
	info, err := os.Lstat(sockPath)
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeSymlink == 0 && info.Mode()&os.ModeSocket != 0
}

func verifyPeerCred(net.Conn) bool {
	return true
}
