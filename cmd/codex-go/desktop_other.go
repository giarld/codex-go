//go:build !windows && !darwin

package main

import (
	"errors"
	"os/exec"
)

func background(cmd *exec.Cmd) {}

func detach()                    {}
func browse(target string) error { return errors.New("当前系统不支持自动打开浏览器") }
