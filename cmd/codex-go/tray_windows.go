package main

import (
	"context"
	_ "embed"
	"runtime"
	"time"

	"fyne.io/systray"
)

//go:embed icons/tray.ico
var notificationIcon []byte

func setTrayIcon() { systray.SetIcon(notificationIcon) }

func trayLoop(ctx context.Context, ready func()) {
	// A non-interactive Windows session may not have Explorer, in which case
	// the native loop can start without a ready callback or a window to close.
	exited := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer close(exited)
		systray.Run(ready, nil)
	}()
	<-ctx.Done()
	select {
	case <-exited:
	case <-time.After(time.Second):
	}
}
