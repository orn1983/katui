//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package katui

// The input pump handles Ctrl+C where terminal signals are unavailable.
func enableTerminalInterrupt(_ int) error { return nil }
