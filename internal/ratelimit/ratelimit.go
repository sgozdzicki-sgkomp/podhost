// Package ratelimit to prosty limiter nieudanych prób (np. logowania):
// po `max` porażkach w oknie czasowym klucz jest blokowany do końca okna.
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

// Blocked mówi, czy klucz przekroczył limit porażek.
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

// Fail rejestruje nieudaną próbę.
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

// Reset czyści licznik (po udanym logowaniu).
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// prune usuwa wygasłe wpisy, a gdy to nie wystarcza – jeden dowolny (ochrona pamięci).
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
