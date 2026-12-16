//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package katui

import (
	"os"

	"golang.org/x/sys/unix"
)

const preferenceLockBusy = unix.EWOULDBLOCK

func tryLockPreferences(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
