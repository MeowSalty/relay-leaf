package logging

import (
	"sync"
	"time"
)

const (
	defaultThrottleWindow = 30 * time.Second
	maxThrottleKeys       = 256
)

type throttleEntry struct {
	lastEmit   time.Time
	suppressed int
}

// Throttler rate-limits repeated failure logs by key while counting suppressed
// occurrences and reporting recovery when Reset is called.
type Throttler struct {
	window  time.Duration
	mu      sync.Mutex
	entries map[string]*throttleEntry
}

func NewThrottler(window time.Duration) *Throttler {
	if window <= 0 {
		window = defaultThrottleWindow
	}
	return &Throttler{
		window:  window,
		entries: make(map[string]*throttleEntry),
	}
}

func (t *Throttler) Allow(key string, now time.Time) (emit bool, suppressed int) {
	if t == nil {
		return true, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.entries[key]
	if !ok {
		if len(t.entries) >= maxThrottleKeys {
			t.evictOldest(now)
		}
		t.entries[key] = &throttleEntry{lastEmit: now}
		return true, 0
	}
	if now.Sub(entry.lastEmit) < t.window {
		entry.suppressed++
		return false, 0
	}
	count := entry.suppressed
	entry.suppressed = 0
	entry.lastEmit = now
	return true, count
}

func (t *Throttler) Reset(key string) (hadFailure bool, suppressed int) {
	if t == nil {
		return false, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	entry, ok := t.entries[key]
	if !ok {
		return false, 0
	}
	suppressed = entry.suppressed
	delete(t.entries, key)
	return true, suppressed
}

func (t *Throttler) evictOldest(now time.Time) {
	var oldestKey string
	var oldestTime time.Time
	for k, e := range t.entries {
		if now.Sub(e.lastEmit) >= t.window {
			delete(t.entries, k)
			continue
		}
		if oldestKey == "" || e.lastEmit.Before(oldestTime) {
			oldestKey = k
			oldestTime = e.lastEmit
		}
	}
	if len(t.entries) >= maxThrottleKeys && oldestKey != "" {
		delete(t.entries, oldestKey)
	}
}
