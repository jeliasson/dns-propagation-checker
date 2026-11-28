package server

import (
	"testing"
	"time"
)

// clock is a manually advanced time source.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }

func newTestLimiter(burst int, window time.Duration) (*limiter, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := newLimiter(burst, window)
	l.now = c.now
	return l, c
}

func TestLimiterAllowsBurstThenBlocks(t *testing.T) {
	l, _ := newTestLimiter(3, time.Minute)

	for i := range 3 {
		if !l.allow("a") {
			t.Fatalf("request %d should have been allowed", i+1)
		}
	}
	if l.allow("a") {
		t.Error("request past the burst should have been blocked")
	}
}

func TestLimiterRefillsOverTime(t *testing.T) {
	l, c := newTestLimiter(6, time.Minute) // one token every 10s

	for range 6 {
		l.allow("a")
	}
	if l.allow("a") {
		t.Fatal("bucket should be empty")
	}

	c.add(9 * time.Second)
	if l.allow("a") {
		t.Error("not enough time has passed for a token")
	}

	c.add(2 * time.Second)
	if !l.allow("a") {
		t.Error("a token should have refilled after 11s")
	}
}

func TestLimiterDoesNotExceedBurstAfterLongIdle(t *testing.T) {
	l, c := newTestLimiter(3, time.Minute)

	l.allow("a")
	c.add(time.Hour)

	for i := range 3 {
		if !l.allow("a") {
			t.Fatalf("request %d should have been allowed after idling", i+1)
		}
	}
	if l.allow("a") {
		t.Error("idling must not grant more than the burst")
	}
}

func TestLimiterKeysAreIndependent(t *testing.T) {
	l, _ := newTestLimiter(1, time.Minute)

	if !l.allow("a") || !l.allow("b") {
		t.Fatal("different keys should have separate budgets")
	}
	if l.allow("a") {
		t.Error("key a should be exhausted")
	}
}

func TestLimiterSweepDropsIdleBuckets(t *testing.T) {
	l, c := newTestLimiter(5, time.Minute)

	l.allow("a")
	c.add(30 * time.Second)
	l.allow("b")

	// Only "a" has been idle long enough to have fully refilled.
	c.add(31 * time.Second)
	l.sweep()

	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.buckets["a"]; ok {
		t.Error("idle bucket a should have been swept")
	}
	if _, ok := l.buckets["b"]; !ok {
		t.Error("recently used bucket b should have been kept")
	}
}

func TestLimiterSweepIsSafeWhenEmpty(t *testing.T) {
	l, _ := newTestLimiter(5, time.Minute)
	l.sweep() // must not panic or divide by zero
}

func TestLimiterAllowNChargesCost(t *testing.T) {
	l, _ := newTestLimiter(10, time.Minute)

	if ok, _ := l.allowN("a", 6); !ok {
		t.Fatal("first 6 of 10 should be allowed")
	}
	if ok, wait := l.allowN("a", 6); ok || wait <= 0 {
		t.Fatalf("second 6 should be refused with a wait, got ok=%v wait=%v", ok, wait)
	}
	// The refusal must not have consumed anything: 4 tokens remain.
	if ok, _ := l.allowN("a", 4); !ok {
		t.Error("a refused request must not consume budget")
	}
	if l.allow("a") {
		t.Error("bucket should now be empty")
	}
}

func TestLimiterAllowNReportsWait(t *testing.T) {
	l, c := newTestLimiter(60, time.Minute) // one token per second

	l.allowN("a", 60)
	ok, wait := l.allowN("a", 10)
	if ok || wait != 10*time.Second {
		t.Fatalf("allowN = %v, %v; want false, 10s", ok, wait)
	}
	c.add(wait)
	if ok, _ := l.allowN("a", 10); !ok {
		t.Error("should be allowed after waiting the reported time")
	}
}

func TestLimiterAllowNOverBurstNeverPasses(t *testing.T) {
	l, _ := newTestLimiter(5, time.Minute)
	if ok, wait := l.allowN("a", 6); ok || wait != time.Minute {
		t.Errorf("allowN over burst = %v, %v; want false, a full refill", ok, wait)
	}
}

func TestLimiterAllowNZeroCostIsFree(t *testing.T) {
	l, _ := newTestLimiter(1, time.Minute)
	if ok, _ := l.allowN("a", 0); !ok {
		t.Fatal("zero cost should always pass")
	}
	if !l.allow("a") {
		t.Error("zero cost must not consume a token")
	}
}
