//go:build cgo

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit -framework CoreGraphics
#import <AppKit/AppKit.h>
#import <CoreGraphics/CoreGraphics.h>

// A standalone CLI has no Info.plist setting LSUIElement. Keep its tray out
// of the Dock too, and do not try to create an application outside Aqua.
static int prepareTray(void) {
	@autoreleasepool {
		CFDictionaryRef session = CGSessionCopyCurrentDictionary();
		if (!session) return 0;
		CFRelease(session);
		// The packaged launcher already has LSUIElement. Requesting the
		// current policy again reports no change, even though it is usable.
		NSApplication *app = [NSApplication sharedApplication];
		return app.activationPolicy == NSApplicationActivationPolicyAccessory ||
			[app setActivationPolicy:NSApplicationActivationPolicyAccessory];
	}
}
*/
import "C"

import (
	"context"
	_ "embed"

	"fyne.io/systray"
)

//go:embed icons/menubar.png
var menuBarIcon []byte

func trayLoop(ctx context.Context, ready func()) {
	if C.prepareTray() != 0 && ctx.Err() == nil {
		systray.Run(ready, nil)
	}
}

func setTrayIcon() { systray.SetTemplateIcon(menuBarIcon, nil) }
