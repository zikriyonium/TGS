package clock

import (
	"sync"
	"testing"
	"time"
)

func TestSystemReturnsUTC(t *testing.T) {
	got := System{}.Now()
	if got.Location() != time.UTC {
		t.Fatalf("Now() location = %v, want UTC", got.Location())
	}
}

func TestFakeAdvanceAndSet(t *testing.T) {
	start := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	f := NewFake(start)
	if !f.Now().Equal(start) {
		t.Fatalf("Now() = %v, want %v", f.Now(), start)
	}

	f.Advance(90 * time.Second)
	want := start.Add(90 * time.Second)
	if !f.Now().Equal(want) {
		t.Fatalf("after Advance Now() = %v, want %v", f.Now(), want)
	}

	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	f.Set(reset)
	if !f.Now().Equal(reset) {
		t.Fatalf("after Set Now() = %v, want %v", f.Now(), reset)
	}
}

func TestFakeConcurrentUse(t *testing.T) {
	f := NewFake(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.Advance(time.Second)
			_ = f.Now()
		}()
	}
	wg.Wait()

	want := time.Date(2026, 1, 1, 0, 0, 50, 0, time.UTC)
	if !f.Now().Equal(want) {
		t.Fatalf("Now() = %v, want %v", f.Now(), want)
	}
}
