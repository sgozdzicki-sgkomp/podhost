// Package ratelimit provides a simple limiter for failed attempts (such as sign-ins):
// after `max` failures in a time window, a key is blocked until the window expires.
package ratelimit

import (
	"sync"
	"time"
)

const maxKeys = 10000

type entry struct {
	fails int
	first time.Time
}

type Limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	m      map[string]*entry
	now    func() time.Time
}

func New(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, m: map[string]*entry{}, now: time.Now}
}

// Blocked reports whether a key has exceeded the failure limit.
func (l *Limiter) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.m[key]
	if e == nil {
		return false
	}
	if l.now().Sub(e.first) > l.window {
		delete(l.m, key)
		return false
	}
	return e.fails >= l.max
}

// Fail records a failed attempt.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e := l.m[key]
	if e == nil || now.Sub(e.first) > l.window {
		if e == nil && len(l.m) >= maxKeys {
			l.prune(now)
		}
		l.m[key] = &entry{fails: 1, first: now}
		return
	}
	e.fails++
}

// Reset clears the counter (after a successful sign-in).
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// prune removes expired entries, and one arbitrary entry if needed (memory protection).
func (l *Limiter) prune(now time.Time) {
	for k, e := range l.m {
		if now.Sub(e.first) > l.window {
			delete(l.m, k)
		}
	}
	if len(l.m) >= maxKeys {
		for k := range l.m {
			delete(l.m, k)
			break
		}
	}
}
