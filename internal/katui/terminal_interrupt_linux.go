package katui

import "golang.org/x/sys/unix"

const (
	terminalGet      = unix.TCGETS
	terminalSet      = unix.TCSETS
	terminalDisabled = 0
)

var otherSignalKeys = [...]int{unix.VQUIT, unix.VSUSP}
