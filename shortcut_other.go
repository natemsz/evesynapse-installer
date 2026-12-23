//go:build !windows

package main

import "errors"

// saveShortcut makes a Windows shortcut.
func saveShortcut(link, target, args string) error {
	return errors.New("shortcuts are only for Windows")
}
