package ratelimit

import (
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l := New(3, time.Minute)
	l.now = func() time.Time { return now }

	for i := 0; i < 2; i++ {
		l.Fail("a")
	}
	if l.Blocked("a") {
		t.Fatal("two failures should not trigger a lockout")
	}
	l.Fail("a")
	if !l.Blocked("a") || l.Blocked("b") {
		t.Fatal("after three failures, 'a' should be blocked and 'b' should not")
	}
	now = now.Add(61 * time.Second)
	if l.Blocked("a") {
		t.Fatal("lockout should expire after the window")
	}
	l.Fail("a")
	l.Fail("a")
	l.Fail("a")
	l.Reset("a")
	if l.Blocked("a") {
		t.Fatal("Reset should clear the lockout")
	}
}

func TestLimiterBoundedMemory(t *testing.T) {
	l := New(1, time.Hour)
	for i := 0; i < maxKeys+500; i++ {
		l.Fail(string(rune('a'+i%26)) + time.Duration(i).String())
	}
	if len(l.m) > maxKeys {
		t.Fatalf("map grew to %d entries", len(l.m))
	}
}
