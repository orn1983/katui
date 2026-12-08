//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package katui

import "golang.org/x/sys/unix"

const (
	terminalGet      = unix.TIOCGETA
	terminalSet      = unix.TIOCSETA
	terminalDisabled = 0xff
)

var otherSignalKeys = [...]int{unix.VQUIT, unix.VSUSP, unix.VDSUSP, unix.VSTATUS}
