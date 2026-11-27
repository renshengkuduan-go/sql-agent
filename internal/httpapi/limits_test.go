package httpapi

import (
	"testing"
	"time"
)

func TestQuotaEnforcesSubjectGlobalConcurrencyAndWindow(t *testing.T) {
	l := newLimiter(Options{RequestsPerMinute: 2, UserConcurrency: 1, GlobalConcurrency: 2})
	now := time.Now()
	l.now = func() time.Time { return now }
	first, ok := l.acquire("alice")
	if !ok {
		t.Fatal("first request refused")
	}
	if _, ok := l.acquire("alice"); ok {
		t.Fatal("subject concurrency ignored")
	}
	second, ok := l.acquire("bob")
	if !ok {
		t.Fatal("unrelated identity blocked")
	}
	if _, ok := l.acquire("carol"); ok {
		t.Fatal("global concurrency ignored")
	}
	first()
	first()
	second()
	next, ok := l.acquire("alice")
	if !ok {
		t.Fatal("released slot not reusable")
	}
	next()
	if _, ok := l.acquire("alice"); ok {
		t.Fatal("per-minute request count ignored")
	}
	now = now.Add(time.Minute)
	last, ok := l.acquire("alice")
	if !ok {
		t.Fatal("quota did not replenish")
	}
	last()
}
