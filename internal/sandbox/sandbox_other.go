//go:build !darwin

package sandbox

import "os"

// Enter does nothing here, and what needs a confined program doesn't run: it is only made for macOS so far.
func Enter(confined bool) {
	if confined {
		os.Exit(0)
	}
}

func Folder() string { panic("there is no sandbox here") }
