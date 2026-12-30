//go:build windows || (darwin && cgo)

package main

import (
	"context"

	"codex-go/internal/admin"
	"fyne.io/systray"
)

type trayLabels struct {
	running, open, tooltip, failed          string
	exit, interrupt, offline, keep, confirm string
}

func trayText(lang string) trayLabels {
	if lang == "en" {
		return trayLabels{
			running:   "Running",
			open:      "Open dashboard",
			tooltip:   "Open a one-time dashboard link",
			failed:    "Could not open browser. Run codex-go web --no-open",
			exit:      "Stop gateway and quit",
			interrupt: "Active requests may be interrupted",
			offline:   "Connected Codex clients will lose model access",
			keep:      "Settings are kept. Restart the gateway to resume.",
			confirm:   "Confirm stop",
		}
	}
	return trayLabels{
		running:   "运行中",
		open:      "打开管理台",
		tooltip:   "打开一次性管理链接",
		failed:    "打开失败，请运行 codex-go web --no-open",
		exit:      "停止网关并退出",
		interrupt: "正在处理的请求可能中断",
		offline:   "已接入的 Codex 将暂时不可用",
		keep:      "保留配置，重启网关后可继续使用",
		confirm:   "确认停止",
	}
}

func runTray(ctx context.Context, addr string, language *admin.Language, open func() error, stop func()) {
	if ctx.Err() != nil {
		return
	}
	trayLoop(ctx, func() {
		labels := trayText(language.Current())
		const prefix = "codex-go " + version + " · "
		systray.SetTooltip("codex-go · " + addr)
		heading := systray.AddMenuItem(prefix+labels.running, "")
		heading.Disable()
		status := systray.AddMenuItem(addr, "")
		status.Disable()
		systray.AddSeparator()
		manage := systray.AddMenuItem(labels.open, labels.tooltip)
		systray.AddSeparator()
		exit := systray.AddMenuItem(labels.exit, "")
		interrupt := exit.AddSubMenuItem(labels.interrupt, "")
		interrupt.Disable()
		offline := exit.AddSubMenuItem(labels.offline, "")
		offline.Disable()
		keep := exit.AddSubMenuItem(labels.keep, "")
		keep.Disable()
		exit.AddSeparator()
		confirm := exit.AddSubMenuItem(labels.confirm, "")
		setTrayIcon()
		go func() {
			<-ctx.Done()
			systray.Quit()
		}()
		go trayActions(ctx, manage.ClickedCh, confirm.ClickedCh, language.Changed(), open, stop, func(err error) {
			if next := trayText(language.Current()); next != labels {
				labels = next
				heading.SetTitle(prefix + labels.running)
				manage.SetTitle(labels.open)
				manage.SetTooltip(labels.tooltip)
				exit.SetTitle(labels.exit)
				interrupt.SetTitle(labels.interrupt)
				offline.SetTitle(labels.offline)
				keep.SetTitle(labels.keep)
				confirm.SetTitle(labels.confirm)
			}
			if err != nil {
				status.SetTitle(labels.failed)
			} else {
				status.SetTitle(addr)
			}
		})
	})
}

// Only a confirmed request may stop the service. Closing a menu or losing
// the desktop must not change the current integration or stop the listener.
func trayActions(ctx context.Context, manage, confirm, changed <-chan struct{}, open func() error, stop func(), report func(error)) {
	var lastError error
	for {
		select {
		case <-ctx.Done():
			return
		case <-manage:
			lastError = open()
		case <-changed:
			// Relabel the existing menu, preserving any browser error.
		case <-confirm:
			stop()
			return
		}
		if ctx.Err() == nil {
			report(lastError)
		}
	}
}
