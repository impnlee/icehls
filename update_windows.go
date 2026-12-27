//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// replaceExecutable moves the running exe to <exe>.old, then puts the new
// binary in its place. The old file is removed on the next start.
func replaceExecutable(newPath, exePath string) error {
	oldPath := exePath + ".old"
	os.Remove(oldPath)
	if err := os.Rename(exePath, oldPath); err != nil {
		return err
	}
	if err := os.Rename(newPath, exePath); err != nil {
		os.Rename(oldPath, exePath)
		return err
	}
	return nil
}

// restartProcess starts the new binary and exits the current process. It
// returns only on error.
func restartProcess(exePath string, args []string) error {
	cmd := exec.Command(exePath, args[1:]...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000200} // CREATE_NEW_PROCESS_GROUP
	if err := cmd.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}

// cleanupOldExecutable removes the backup left by an earlier update.
func cleanupOldExecutable() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	os.Remove(exe + ".old")
}
