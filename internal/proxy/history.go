package proxy

import (
	"encoding/json/v2"
	"errors"
	"io"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"codex-go/internal/config"
	"codex-go/internal/filelock"
)

const (
	retention        = 72 * time.Hour
	usageLockTimeout = 5 * time.Second
	// A full window with dozens of busy sources can exceed 32 MiB.
	// Never publish a snapshot that the next launch would refuse to read.
	maxUsageFile = 128 << 20
	// Provider IDs cannot be empty. Keep the subscription outside the
	// provider namespace even if a user names a provider "subscription".
	subscription = ""
)

type Statistics struct {
	Since        time.Time         `json:"since"`
	Subscription Counts            `json:"subscription"`
	ThirdParty   Counts            `json:"third_party"`
	Providers    map[string]Counts `json:"providers"`
	StorageError bool              `json:"storage_error"`
}

// UsageReport groups completed requests in equal intervals, oldest first.
// The empty source key represents the subscription, just as on disk.
type UsageReport struct {
	Statistics
	StartMinute int64               `json:"start_minute"`
	StepMinutes int                 `json:"step_minutes"`
	Points      []map[string]Counts `json:"points"`
}

// Only completed, per-minute totals go to disk. No model, request/response
// ID, prompt, credential or account information is needed to resume.
type usageFile struct {
	Since   time.Time    `json:"since"`
	Minutes usageMinutes `json:"minutes"`
}

type usageMinutes map[int64]map[string]Counts

func (m usageMinutes) add(minute int64, id string, v Counts) {
	bucket := m[minute]
	if bucket == nil {
		bucket = make(map[string]Counts)
		m[minute] = bucket
	}
	total := bucket[id]
	total.add(v)
	total.LastMS = v.LastMS
	bucket[id] = total
}

func (m usageMinutes) merge(delta usageMinutes) {
	for minute, bucket := range delta {
		for id, v := range bucket {
			m.add(minute, id, v)
		}
	}
}

var errUsageSize = errors.New("用量文件超过大小限制")

func (data *usageFile) decode(src io.Reader, limit int64) error {
	r := &io.LimitedReader{R: src, N: limit + 1}
	err := json.UnmarshalRead(r, data)
	if r.N == 0 {
		return errUsageSize
	}
	if err == nil && data.Minutes == nil {
		return os.ErrInvalid
	}
	return err
}

type usageWriter struct {
	dst  io.Writer
	left int64
}

func (w *usageWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.left {
		return 0, errUsageSize
	}
	n, err := w.dst.Write(p)
	w.left -= int64(n)
	return n, err
}

func (data *usageFile) save(path string, limit int64) error {
	return config.WriteAtomicFunc(path, func(w io.Writer) error {
		return json.MarshalWrite(&usageWriter{dst: w, left: limit}, data)
	})
}

type usageHistory struct {
	mu                  sync.Mutex
	data                usageFile
	pending             usageMinutes // Local completions since the last successful write.
	saved               os.FileInfo  // Only the writer goroutine checks the disk version.
	inflight            map[string]int64
	dirty, storageError bool
	readOnly            bool
	path                string
	stop, done          chan struct{}
	closeOnce           sync.Once
}

func newHistory(path string) *usageHistory {
	h := loadHistory(path)
	go h.run()
	return h
}

func loadHistory(path string) *usageHistory {
	h := &usageHistory{
		path:     path,
		inflight: make(map[string]int64),
		data:     usageFile{Since: time.Now(), Minutes: make(usageMinutes)},
		pending:  make(usageMinutes),
		stop:     make(chan struct{}), done: make(chan struct{}),
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		// Windows readers can prevent a concurrent atomic rename.
		guard, err := filelock.Acquire(path+".lock", usageLockTimeout)
		if err == nil {
			err = h.reload()
			guard.Close()
		}
		if err != nil {
			// A busy writer can be retried. Preserve unreadable originals.
			h.readOnly = !errors.Is(err, filelock.ErrBusy)
			h.storageError = true
		}
	}
	return h
}

func (h *usageHistory) unchanged(info os.FileInfo) bool {
	return h.saved != nil && h.saved.Size() == info.Size() && h.saved.ModTime().Equal(info.ModTime()) && os.SameFile(h.saved, info)
}

// Under the sidecar lock, rebase only our unsaved increments onto a snapshot
// published by another process. Never add the previously shared totals twice.
func (h *usageHistory) reload() error {
	f, err := os.Open(h.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if h.unchanged(info) {
		return nil
	}
	var disk usageFile
	if err := disk.decode(f, maxUsageFile); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	disk.Minutes.merge(h.pending)
	if h.data.Since.Before(disk.Since) {
		disk.Since = h.data.Since
	}
	h.data, h.saved = disk, info
	return nil
}

func (h *usageHistory) record(now time.Time, id string, v Counts) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inflight[id]--
	if h.inflight[id] == 0 {
		delete(h.inflight, id)
	}
	minute := now.Unix() / 60
	h.data.Minutes.add(minute, id, v)
	if !h.readOnly {
		h.pending.add(minute, id, v)
	}
	h.dirty = true
}

func (h *usageHistory) prune(now time.Time) {
	cutoff := now.Add(-retention)
	for minute := range h.data.Minutes {
		if minute <= cutoff.Unix()/60 || minute > now.Unix()/60 {
			delete(h.data.Minutes, minute)
			delete(h.pending, minute)
			h.dirty = true
		}
	}
	if h.data.Since.Before(cutoff) {
		h.data.Since = cutoff
	} else if h.data.Since.After(now) {
		h.data.Since = now
	}
}

func (g *Gateway) Stats() Statistics {
	return g.usage(retention, 0).Statistics
}

// Request a bounded series only on the statistics page. The overview and
// CLI still receive just totals, calculated from exactly the same buckets.
func (g *Gateway) Usage(hours int) (UsageReport, error) {
	var step int
	switch hours {
	case 1:
		step = 5
	case 24:
		step = 30
	case 72:
		step = 60
	default:
		return UsageReport{}, errors.New("请选择 1、24 或 72 小时")
	}
	return g.usage(time.Duration(hours)*time.Hour, step), nil
}

func (g *Gateway) usage(window time.Duration, step int) UsageReport {
	s := g.active.Load()
	h := s.history
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	h.prune(now)
	// Include the current minute and exclude the minute at the cutoff.
	start := now.Add(-window)
	out := UsageReport{
		Statistics:  Statistics{Since: h.data.Since, Providers: make(map[string]Counts), StorageError: h.storageError},
		StartMinute: start.Unix()/60 + 1, StepMinutes: step,
	}
	if out.Since.Before(start) {
		out.Since = start
	}
	if step > 0 {
		out.Points = make([]map[string]Counts, int(window/time.Minute)/step)
	}
	for id := range s.transports {
		out.Providers[id] = Counts{}
	}
	latest := make(map[string]int64)
	for minute, bucket := range h.data.Minutes {
		if minute < out.StartMinute {
			continue
		}
		var point map[string]Counts
		if step > 0 {
			index := (minute - out.StartMinute) / int64(step)
			if out.Points[index] == nil {
				out.Points[index] = make(map[string]Counts)
			}
			point = out.Points[index]
		}
		for id, v := range bucket {
			if point != nil {
				value := point[id]
				value.add(v)
				point[id] = value
			}
			c := out.Providers[id]
			c.add(v)
			if minute >= latest[id] {
				latest[id], c.LastMS = minute, v.LastMS
			}
			out.Providers[id] = c
		}
	}
	for id, n := range h.inflight {
		c := out.Providers[id]
		c.Inflight, c.Requests = n, c.Requests+n
		out.Providers[id] = c
	}
	out.Subscription = out.Providers[subscription]
	delete(out.Providers, subscription)
	for id, c := range out.Providers {
		if !strings.HasPrefix(id, config.PlanPrefix) {
			out.ThirdParty.add(c)
		}
	}
	return out
}

// A single writer coalesces bursts and prunes expired minutes even while
// idle. Disk sync must never delay an upstream stream or a WebSocket frame.
func (h *usageHistory) run() {
	defer close(h.done)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			h.flush(true)
		case <-h.stop:
			h.flush(false)
			return
		}
	}
}

func (h *usageHistory) close() {
	h.closeOnce.Do(func() { close(h.stop) })
	<-h.done
}

func (h *usageHistory) flush(periodic bool) {
	h.mu.Lock()
	if periodic || h.dirty {
		h.prune(time.Now())
	}
	dirty := h.dirty
	h.mu.Unlock()
	if h.readOnly {
		return // Preserve the original file, not expired in-memory minutes.
	}

	// A draining instance may finish after the new listener starts. Pick up
	// its last completions even if the new process has no requests of its own.
	if !dirty {
		if !periodic {
			return
		}
		if info, err := os.Stat(h.path); err != nil || h.unchanged(info) {
			return
		}
	}
	err := h.syncFile()
	h.mu.Lock()
	h.storageError = err != nil
	// A size failure can't improve until a record or pruning changes the data.
	if err != nil && !errors.Is(err, errUsageSize) {
		h.dirty = true
	}
	h.mu.Unlock()
}

func (h *usageHistory) syncFile() error {
	guard, err := filelock.Acquire(h.path+".lock", usageLockTimeout)
	if err != nil {
		return err
	}
	defer guard.Close()
	if err := h.reload(); err != nil {
		return err
	}
	h.mu.Lock()
	h.prune(time.Now())
	if !h.dirty {
		h.mu.Unlock()
		return nil
	}
	data := usageFile{Since: h.data.Since, Minutes: make(usageMinutes, len(h.data.Minutes))}
	for minute, bucket := range h.data.Minutes {
		data.Minutes[minute] = maps.Clone(bucket)
	}
	batch := h.pending
	h.pending = make(usageMinutes)
	h.dirty = false
	h.mu.Unlock()

	if err := data.save(h.path, maxUsageFile); err != nil {
		h.mu.Lock()
		batch.merge(h.pending)
		h.pending = batch
		h.mu.Unlock()
		return err
	}
	// Stat the open handle to capture Windows file identity before releasing
	// the lock. If stat fails, force a fresh read before the next publish.
	h.saved = nil
	if f, err := os.Open(h.path); err == nil {
		h.saved, _ = f.Stat()
		f.Close()
	}
	return nil
}
