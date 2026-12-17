package discovery

import (
	"sync"
	"time"
)

const (
	// DefaultBeaconRatePerSource is the sustained beacon rate accepted from one source IP.
	// A healthy peer sends one beacon every couple of seconds.
	DefaultBeaconRatePerSource = 5.0
	// DefaultBeaconBurstPerSource is the short burst a source may send before it is throttled.
	DefaultBeaconBurstPerSource = 10
	// DefaultMaxDiscoveredPeers caps how many non-manual peers the table will hold.
	DefaultMaxDiscoveredPeers = 256

	maxTrackedSources = 4096
	sourceIdleAfter   = time.Minute
)

type sourceBucket struct {
	tokens float64
	last   time.Time
}

// sourceLimiter is a token bucket per source IP with a bounded number of tracked sources.
type sourceLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	sources map[string]*sourceBucket
}

func newSourceLimiter(rate float64, burst int) *sourceLimiter {
	return &sourceLimiter{
		rate:    rate,
		burst:   float64(burst),
		sources: make(map[string]*sourceBucket),
	}
}

// allow reports whether one more datagram from source is within its budget at now.
func (l *sourceLimiter) allow(source string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.sources[source]
	if !ok {
		if len(l.sources) >= maxTrackedSources {
			l.pruneLocked(now)
			if len(l.sources) >= maxTrackedSources {
				return false
			}
		}
		l.sources[source] = &sourceBucket{tokens: l.burst - 1, last: now}
		return true
	}

	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func (l *sourceLimiter) pruneLocked(now time.Time) {
	for source, b := range l.sources {
		if now.Sub(b.last) > sourceIdleAfter {
			delete(l.sources, source)
		}
	}
}
