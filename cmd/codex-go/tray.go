//go:build windows || (darwin && cgo)

package main

import (
	"context"

	"fyne.io/systray"
)

func runTray(ctx context.Context, addr string, open func() error, stop func()) {
	if ctx.Err() != nil {
		return
	}
	trayLoop(ctx, func() {
		systray.SetTooltip("codex-go · " + addr)
		systray.AddMenuItem("codex-go "+version+" · 运行中", "").Disable()
		status := systray.AddMenuItem(addr, "")
		status.Disable()
		systray.AddSeparator()
		manage := systray.AddMenuItem("打开管理台", "打开一次性管理链接")
		systray.AddSeparator()
		exit := systray.AddMenuItem("停止网关并退出", "")
		exit.AddSubMenuItem("正在处理的请求可能中断", "").Disable()
		exit.AddSubMenuItem("已接入的 Codex 将暂时不可用", "").Disable()
		exit.AddSubMenuItem("保留配置，重启网关后可继续使用", "").Disable()
		exit.AddSeparator()
		confirm := exit.AddSubMenuItem("确认停止", "")
		setTrayIcon()
		go func() {
			<-ctx.Done()
			systray.Quit()
		}()
		go trayActions(ctx, manage.ClickedCh, confirm.ClickedCh, open, stop, func(err error) {
			if err != nil {
				status.SetTitle("打开失败，请运行 codex-go web --no-open")
			} else {
				status.SetTitle(addr)
			}
		})
	})
}

// Only a confirmed request may stop the service. Closing a menu or losing
// the desktop must not change the current integration or stop the listener.
func trayActions(ctx context.Context, manage, confirm <-chan struct{}, open func() error, stop func(), report func(error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-manage:
			err := open()
			if ctx.Err() == nil {
				report(err)
			}
		case <-confirm:
			stop()
			return
		}
	}
}
