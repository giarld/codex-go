// Package filelock coordinates local writers using a stable sidecar file.
package filelock

import (
	"errors"
	"os"
	"time"
)

var ErrBusy = errors.New("file lock already held")

// Acquire returns an exclusive lock released by closing the returned file.
// Keep the sidecar in place so all processes lock the same file even when
// the data file is atomically replaced. A zero timeout tries just once.
func Acquire(path string, timeout time.Duration) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err = tryLock(f)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, ErrBusy) || !time.Now().Before(deadline) {
			f.Close()
			return nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}
