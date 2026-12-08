//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package katui

import "golang.org/x/sys/unix"

// tcell uses raw mode. Only restore the interrupt key so the kernel can
// deliver Ctrl+C independently of tview's event loop.
func enableTerminalInterrupt(fd int) error {
	state, err := unix.IoctlGetTermios(fd, terminalGet)
	if err != nil {
		return err
	}
	state.Lflag |= unix.ISIG
	state.Cc[unix.VINTR] = 3
	for _, index := range otherSignalKeys {
		state.Cc[index] = terminalDisabled
	}
	return unix.IoctlSetTermios(fd, terminalSet, state)
}
