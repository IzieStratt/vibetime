package cli

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableANSI turns on escape codes; older consoles that refuse get plain text.
func enableANSI(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return false
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}
