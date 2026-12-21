//go:build windows

package main

import (
	"os/exec"
	"time"
)

func configureChildProcess(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}

func killChildProcess(cmd *exec.Cmd) {
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
