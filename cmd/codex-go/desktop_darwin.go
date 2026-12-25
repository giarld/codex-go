package main

import (
	"os/exec"
	"syscall"
)

// Give the gateway its own session so closing Terminal doesn't send it SIGHUP.
func background(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func detach() {}

func browse(target string) error {
	return exec.Command("/usr/bin/open", target).Run()
}
