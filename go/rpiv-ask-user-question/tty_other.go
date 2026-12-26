//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd

package rpivaskuserquestion

import "os"

func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
