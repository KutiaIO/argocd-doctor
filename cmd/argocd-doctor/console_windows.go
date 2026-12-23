package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableColor turns on escape sequences, which older Windows consoles print as
// text by default. It reports whether the console supports them.
func enableColor(f *os.File) bool {
	handle := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(handle, &mode); err != nil {
		return false
	}
	return windows.SetConsoleMode(handle, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}
