package ingest

import (
	"log/slog"
	"sync"
	"time"
)

// BurstDetector accumulates alerts that arrive close together. When the
// count crosses `threshold` within `window`, they are flushed as ONE
// burst investigation instead of many single investigations.
type BurstDetector struct {
	mu        sync.Mutex
	window    time.Duration
	threshold int
	buffer    []Alert
	timer     *time.Timer
	onFlush   func(alerts []Alert, isBurst bool)
}

func NewBurstDetector(window time.Duration, threshold int, onFlush func([]Alert, bool)) *BurstDetector {
	if window <= 0 {
		window = 60 * time.Second
	}
	if threshold <= 0 {
		threshold = 5
	}
	return &BurstDetector{
		window:    window,
		threshold: threshold,
		onFlush:   onFlush,
	}
}

// Add appends an alert. If the buffer reaches the threshold, it flushes
// immediately as a burst. Otherwise, it (re)starts a timer to flush the
// buffer as "normal" after `window`.
func (b *BurstDetector) Add(a Alert) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.buffer = append(b.buffer, a)

	// Threshold reached → flush immediately as burst.
	if len(b.buffer) >= b.threshold {
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
		alerts := b.buffer
		b.buffer = nil
		slog.Info("ingest: burst detected",
			"count", len(alerts),
			"threshold", b.threshold)
		// Flush in a separate goroutine to not hold the lock.
		go b.onFlush(alerts, true)
		return
	}

	// First alert in the window → start the timer.
	if b.timer == nil {
		b.timer = time.AfterFunc(b.window, b.flushTimer)
	}
}

// flushTimer is called by the window timer. It flushes whatever is in
// the buffer as normal (non-burst) alerts.
func (b *BurstDetector) flushTimer() {
	b.mu.Lock()
	alerts := b.buffer
	b.buffer = nil
	b.timer = nil
	b.mu.Unlock()

	if len(alerts) == 0 {
		return
	}

	slog.Info("ingest: window closed",
		"count", len(alerts),
		"mode", "normal")
	b.onFlush(alerts, false)
}

// Close stops the timer and flushes any remaining alerts.
func (b *BurstDetector) Close() {
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	alerts := b.buffer
	b.buffer = nil
	b.mu.Unlock()

	if len(alerts) > 0 {
		b.onFlush(alerts, false)
	}
}