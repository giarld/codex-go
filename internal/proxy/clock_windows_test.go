package proxy

import (
	"syscall"
	"time"
	"unsafe"
)

// On this Windows build time.Now can quantize local requests to zero. Use
// QueryPerformanceCounter in this measurement only, never in the service.
var performanceCounter = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceCounter")
var performanceFrequency = syscall.NewLazyDLL("kernel32.dll").NewProc("QueryPerformanceFrequency")

func latencyClock() time.Duration {
	var ticks, hz int64
	if ok, _, _ := performanceFrequency.Call(uintptr(unsafe.Pointer(&hz))); ok == 0 {
		panic("no performance counter")
	}
	if ok, _, _ := performanceCounter.Call(uintptr(unsafe.Pointer(&ticks))); ok == 0 {
		panic("counter failed")
	}
	return time.Duration(ticks/hz)*time.Second + time.Duration(ticks%hz)*time.Second/time.Duration(hz)
}
