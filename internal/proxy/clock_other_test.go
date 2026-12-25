//go:build !windows

package proxy

import "time"

var epoch = time.Now()

func latencyClock() time.Duration { return time.Since(epoch) }
