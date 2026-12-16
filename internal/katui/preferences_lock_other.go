//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package katui

import (
	"errors"
	"os"
)

var preferenceLockBusy = errors.New("inspector preferences are busy")

// On platforms without file locks, the process mutex still protects web tabs.
func tryLockPreferences(*os.File) error { return nil }
