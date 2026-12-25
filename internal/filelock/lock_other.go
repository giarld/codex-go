//go:build !windows && !darwin && !linux && !freebsd && !openbsd && !netbsd && !dragonfly

package filelock

import (
	"errors"
	"os"
)

func tryLock(*os.File) error { return errors.ErrUnsupported }
