package ingest

import (
	"sync"
	"time"
)

// Deduplicator remembers recently-seen alert fingerprints so repeated
// webhooks (or Alertmanager repeat_interval) don't trigger duplicate
// investigations. Entries expire after TTL.
type Deduplicator struct {
	mu   sync.Mutex
	seen map[string]time.Time
	ttl  time.Duration
	stop chan struct{}
}

func NewDeduplicator(ttl time.Duration) *Deduplicator {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	d := &Deduplicator{
		seen: make(map[string]time.Time),
		ttl:  ttl,
		stop: make(chan struct{}),
	}
	go d.gc()
	return d
}

// ShouldProcess returns true if the fingerprint is new or the TTL has
// expired. Returns false if it was seen within the TTL.
func (d *Deduplicator) ShouldProcess(fingerprint string) bool {
	if fingerprint == "" {
		return true // no fingerprint → can't deduplicate
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	now := time.Now()
	if t, ok := d.seen[fingerprint]; ok && now.Sub(t) < d.ttl {
		return false
	}
	d.seen[fingerprint] = now
	return true
}

// Forget removes a fingerprint. Call this on resolved alerts so the
// next firing starts fresh.
func (d *Deduplicator) Forget(fingerprint string) {
	d.mu.Lock()
	delete(d.seen, fingerprint)
	d.mu.Unlock()
}

// Close stops the background GC.
func (d *Deduplicator) Close() {
	select {
	case <-d.stop:
	default:
		close(d.stop)
	}
}

func (d *Deduplicator) gc() {
	ticker := time.NewTicker(d.ttl)
	defer ticker.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-ticker.C:
			cutoff := time.Now().Add(-d.ttl)
			d.mu.Lock()
			for fp, t := range d.seen {
				if t.Before(cutoff) {
					delete(d.seen, fp)
				}
			}
			d.mu.Unlock()
		}
	}
}