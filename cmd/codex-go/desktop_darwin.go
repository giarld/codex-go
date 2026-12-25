package main

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

// Give the gateway its own session so closing Terminal doesn't send it SIGHUP.
func background(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func detach() {}

func browse(target string) error {
	// Leave room for the HTTP proof (2s) and health check (4s) within
	// the launcher's 10s reply deadline. Socket deadlines can't stop open.
	return runBrowser("/usr/bin/open", target, 3*time.Second)
}

func runBrowser(program, target string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := exec.CommandContext(ctx, program, target).Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
