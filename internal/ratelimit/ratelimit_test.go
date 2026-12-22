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
		t.Fatal("2 porażki to jeszcze nie blokada")
	}
	l.Fail("a")
	if !l.Blocked("a") || l.Blocked("b") {
		t.Fatal("po 3 porażkach 'a' ma być zablokowane, 'b' nie")
	}
	now = now.Add(61 * time.Second)
	if l.Blocked("a") {
		t.Fatal("blokada powinna wygasnąć po oknie")
	}
	l.Fail("a")
	l.Fail("a")
	l.Fail("a")
	l.Reset("a")
	if l.Blocked("a") {
		t.Fatal("Reset powinien zdjąć blokadę")
	}
}

func TestLimiterBoundedMemory(t *testing.T) {
	l := New(1, time.Hour)
	for i := 0; i < maxKeys+500; i++ {
		l.Fail(string(rune('a'+i%26)) + time.Duration(i).String())
	}
	if len(l.m) > maxKeys {
		t.Fatalf("mapa urosła do %d", len(l.m))
	}
}
