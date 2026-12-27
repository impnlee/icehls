//go:build !windows

package main

import (
	"errors"
	"os"
	"syscall"
)

// replaceExecutable swaps the binary atomically. On Unix the running file can
// be replaced safely.
func replaceExecutable(newPath, exePath string) error {
	return os.Rename(newPath, exePath)
}

// restartProcess replaces the current process with a new one. It returns only
// on error.
func restartProcess(exePath string, args []string) error {
	return syscall.Exec(exePath, args, os.Environ())
}

func cleanupOldExecutable() {}

// startRestartHelper is only used on Windows services.
func startRestartHelper(exe string) error {
	return errors.New("service restart helper is only for Windows")
}
