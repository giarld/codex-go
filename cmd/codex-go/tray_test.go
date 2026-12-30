//go:build windows || (darwin && cgo)

package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestTrayLanguages(t *testing.T) {
	zh, en := trayText("zh-CN"), trayText("en")
	if zh.open != "打开管理台" || zh.confirm != "确认停止" || en.open != "Open dashboard" || en.confirm != "Confirm stop" {
		t.Fatal("unexpected tray actions")
	}
	for _, label := range []string{en.running, en.open, en.tooltip, en.failed, en.exit, en.interrupt, en.offline, en.keep, en.confirm} {
		if label == "" || strings.ContainsFunc(label, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			t.Fatalf("untranslated tray item %q", label)
		}
	}
}

func TestTrayActions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	manage, confirm := make(chan struct{}), make(chan struct{})
	changed := make(chan struct{})
	reports := make(chan error)
	once := errors.New("browser unavailable")
	var opens, stops int
	done := make(chan struct{})
	go func() {
		defer close(done)
		trayActions(ctx, manage, confirm, changed, func() error {
			opens++
			if opens == 1 {
				return once
			}
			return nil
		}, func() { stops++ }, func(err error) { reports <- err })
	}()
	for i, event := range []chan struct{}{manage, changed, manage} {
		want := []error{once, once, nil}[i]
		select {
		case event <- struct{}{}:
		case <-ctx.Done():
			t.Fatal("tray stopped accepting open requests")
		}
		select {
		case got := <-reports:
			if got != want {
				t.Fatalf("browser error: got %v, want %v", got, want)
			}
		case <-ctx.Done():
			t.Fatal("missing tray feedback")
		}
	}
	select {
	case confirm <- struct{}{}:
	case <-ctx.Done():
		t.Fatal("tray did not accept confirmation")
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("tray remained active after stop")
	}
	if opens != 2 || stops != 1 {
		t.Fatalf("opens=%d stops=%d", opens, stops)
	}
}

func TestTrayShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	trayActions(ctx, nil, nil, nil, func() error {
		t.Fatal("opened browser on shutdown")
		return nil
	}, func() { t.Fatal("issued a second stop") }, func(error) { t.Fatal("updated closed tray") })
}
