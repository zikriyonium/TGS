package audit

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

type fakeStore struct {
	mu      sync.Mutex
	batches [][]Event
	failing int
	err     error
	gate    chan struct{}
}

func (f *fakeStore) Insert(ctx context.Context, events []Event) error {
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.failing > 0 {
		f.failing--
		return apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")
	}
	f.batches = append(f.batches, append([]Event(nil), events...))
	return nil
}

func (f *fakeStore) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, b := range f.batches {
		n += len(b)
	}
	return n
}

func (f *fakeStore) batchSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int
	for _, b := range f.batches {
		out = append(out, len(b))
	}
	return out
}

func eventN(n int) Event {
	return Event{At: t0, Source: "api", Action: "thing_done", Target: string(rune('a' + n%26))}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func closeWriter(t *testing.T, w *Writer) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return w.Close(ctx)
}

func TestFullBatchesAreWrittenAtOnce(t *testing.T) {
	store := &fakeStore{}
	w, err := NewWriter(WriterConfig{Store: store, BatchSize: 3, FlushEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		w.Emit(eventN(i))
	}
	eventually(t, "two batches", func() bool { return store.total() == 6 })
	if sizes := store.batchSizes(); len(sizes) != 2 || sizes[0] != 3 || sizes[1] != 3 {
		t.Fatalf("batches = %v, want 3 and 3", sizes)
	}
	if err := closeWriter(t, w); err != nil {
		t.Fatal(err)
	}
	if s := w.Stats(); s.Written != 6 || s.Dropped != 0 || s.Lost != 0 {
		t.Fatalf("stats = %+v", s)
	}
}

func TestAPartialBatchIsWrittenOnTheTimer(t *testing.T) {
	store := &fakeStore{}
	w, err := NewWriter(WriterConfig{Store: store, BatchSize: 100, FlushEvery: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer closeWriter(t, w)

	w.Emit(eventN(1))
	w.Emit(eventN(2))
	eventually(t, "the timer to flush", func() bool { return store.total() == 2 })
}

func TestAFailedBatchIsTriedAgain(t *testing.T) {
	store := &fakeStore{failing: 2}
	w, err := NewWriter(WriterConfig{Store: store, BatchSize: 2, FlushEvery: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	w.Emit(eventN(1))
	w.Emit(eventN(2))
	w.Emit(eventN(3))

	eventually(t, "all events to be written", func() bool { return store.total() == 3 })
	if s := w.Stats(); s.FailedBatches < 2 || s.Lost != 0 {
		t.Fatalf("stats = %+v; two failures must be counted and nothing lost", s)
	}
	if err := closeWriter(t, w); err != nil {
		t.Fatal(err)
	}

	order := ""
	store.mu.Lock()
	for _, b := range store.batches {
		for _, e := range b {
			order += e.Target
		}
	}
	store.mu.Unlock()
	if order != "bcd" {
		t.Fatalf("events written in the order %q, want bcd", order)
	}
}

func TestAFullQueueDropsInsteadOfBlocking(t *testing.T) {
	store := &fakeStore{gate: make(chan struct{})}
	w, err := NewWriter(WriterConfig{Store: store, QueueSize: 5, BatchSize: 1, FlushEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	for i := 0; i < 20; i++ {
		w.Emit(eventN(i))
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("Emit must never block")
	}
	dropped := w.Stats().Dropped
	if dropped < 10 || dropped > 15 {
		t.Fatalf("dropped = %d, want between 10 and 15 (the queue holds 5, one event is being written)", dropped)
	}

	close(store.gate)
	if err := closeWriter(t, w); err != nil {
		t.Fatal(err)
	}
	if got := int64(store.total()); got != 20-dropped {
		t.Fatalf("written = %d, want %d: everything that was not dropped", got, 20-dropped)
	}
}

func TestCloseWritesWhatIsLeft(t *testing.T) {
	store := &fakeStore{}
	w, err := NewWriter(WriterConfig{Store: store, BatchSize: 100, FlushEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		w.Emit(eventN(i))
	}
	if err := closeWriter(t, w); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if store.total() != 5 {
		t.Fatalf("written = %d, want 5", store.total())
	}
	if err := closeWriter(t, w); err != nil {
		t.Fatalf("closing twice must not fail: %v", err)
	}

	w.Emit(eventN(9))
	if s := w.Stats(); s.Dropped != 1 {
		t.Fatalf("an event after Close must be dropped: %+v", s)
	}
}

func TestCloseReportsLostEvents(t *testing.T) {
	store := &fakeStore{failing: 1 << 30}
	w, err := NewWriter(WriterConfig{Store: store, BatchSize: 100, FlushEvery: time.Hour, CloseTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		w.Emit(eventN(i))
	}

	if err := closeWriter(t, w); apperr.CodeOf(err) != "audit_events_lost" {
		t.Fatalf("Close() error = %v, want audit_events_lost", err)
	}
	if s := w.Stats(); s.Lost != 3 || s.Written != 0 {
		t.Fatalf("stats = %+v", s)
	}
}

func TestEventsTheDatabaseRefusesForGoodAreGivenUp(t *testing.T) {
	store := &fakeStore{err: apperr.New(apperr.KindInvalid, "database_constraint_violation", "refused")}
	w, err := NewWriter(WriterConfig{Store: store, BatchSize: 2, FlushEvery: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	w.Emit(eventN(1))
	w.Emit(eventN(2))

	eventually(t, "the batch to be given up", func() bool { return w.Stats().Lost == 2 })

	store.mu.Lock()
	store.err = nil
	store.mu.Unlock()
	w.Emit(eventN(3))
	w.Emit(eventN(4))
	eventually(t, "later events to be written", func() bool { return store.total() == 2 })
	if s := w.Stats(); s.FailedBatches != 0 {
		t.Fatalf("a refusal is not a failure to retry: %+v", s)
	}
	_ = closeWriter(t, w)
}

func TestInvalidEventsAreNotQueued(t *testing.T) {
	store := &fakeStore{}
	w, err := NewWriter(WriterConfig{Store: store, FlushEvery: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	w.Emit(Event{Source: "api", Action: "Bad Action", At: t0})
	w.Emit(eventN(1))

	eventually(t, "the valid event", func() bool { return store.total() == 1 })
	if s := w.Stats(); s.Invalid != 1 {
		t.Fatalf("stats = %+v", s)
	}
	_ = closeWriter(t, w)
}

func TestCloseTimeout(t *testing.T) {
	store := &fakeStore{gate: make(chan struct{})}
	w, err := NewWriter(WriterConfig{Store: store, BatchSize: 1, FlushEvery: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	w.Emit(eventN(1))

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); apperr.CodeOf(err) != "audit_close_timeout" {
		t.Fatalf("Close() error = %v, want audit_close_timeout", err)
	}
	close(store.gate)
	if err := closeWriter(t, w); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("closing again once the database answers: %v", err)
	}
}

func TestNewWriterValidation(t *testing.T) {
	if _, err := NewWriter(WriterConfig{}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no store: %v", err)
	}
	for _, cfg := range []WriterConfig{
		{Store: &fakeStore{}, QueueSize: -1},
		{Store: &fakeStore{}, BatchSize: -1},
		{Store: &fakeStore{}, FlushEvery: -time.Second},
		{Store: &fakeStore{}, CloseTimeout: -time.Second},
	} {
		if _, err := NewWriter(cfg); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("config %+v: err = %v, want invalid", cfg, err)
		}
	}
}
