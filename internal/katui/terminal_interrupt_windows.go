package katui

import "golang.org/x/sys/windows"

// Let the console deliver Ctrl+C as os.Interrupt instead of an input event.
func enableTerminalInterrupt(fd int) error {
	input := windows.Handle(fd)
	var mode uint32
	if err := windows.GetConsoleMode(input, &mode); err != nil {
		return err
	}
	return windows.SetConsoleMode(input, mode|windows.ENABLE_PROCESSED_INPUT)
}
