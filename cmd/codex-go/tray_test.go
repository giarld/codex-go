//go:build windows || (darwin && cgo)

package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTrayActions(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	manage, confirm := make(chan struct{}), make(chan struct{})
	reports := make(chan error)
	once := errors.New("browser unavailable")
	var opens, stops int
	done := make(chan struct{})
	go func() {
		defer close(done)
		trayActions(ctx, manage, confirm, func() error {
			opens++
			if opens == 1 {
				return once
			}
			return nil
		}, func() { stops++ }, func(err error) { reports <- err })
	}()
	for _, want := range []error{once, nil} {
		select {
		case manage <- struct{}{}:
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
	trayActions(ctx, nil, nil, func() error {
		t.Fatal("opened browser on shutdown")
		return nil
	}, func() { t.Fatal("issued a second stop") }, func(error) { t.Fatal("updated closed tray") })
}
