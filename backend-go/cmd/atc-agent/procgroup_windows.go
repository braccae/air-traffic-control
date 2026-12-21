//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
)

// setProcessGroup is a no-op on Windows: there is no POSIX process group to
// join, so the child keeps the default process attributes.
func setProcessGroup(cmd *exec.Cmd) {}

// killProcessGroup terminates the direct child process.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
