package eventbus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/retry"
)

var fastRetry = retry.Policy{MaxAttempts: 3, InitialDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond, Multiplier: 2}

func newBus(t *testing.T, opts Options) *Memory {
	t.Helper()
	m, err := NewMemory(opts)
	if err != nil {
		t.Fatalf("NewMemory() error = %v", err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func ev(id string) Event {
	return Event{ID: id, Type: "test.event", Version: 1, Key: "k", OccurredAt: time.Unix(0, 0).UTC()}
}

func recv[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for value")
		var zero T
		return zero
	}
}

func collect(got chan Event) Handler {
	return func(_ context.Context, e Event) error {
		got <- e
		return nil
	}
}

func TestDeliversInPublishOrder(t *testing.T) {
	m := newBus(t, Options{Retry: fastRetry})
	got := make(chan Event, 16)
	if _, err := m.Subscribe("t", collect(got)); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 10; i++ {
		if err := m.Publish(context.Background(), "t", ev(fmt.Sprintf("e%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		if e := recv(t, got); e.ID != fmt.Sprintf("e%d", i) {
			t.Fatalf("event %d has ID %q", i, e.ID)
		}
	}
}

func TestFanOutAndTopicIsolation(t *testing.T) {
	m := newBus(t, Options{Retry: fastRetry})
	a1 := make(chan Event, 4)
	a2 := make(chan Event, 4)
	b := make(chan Event, 4)
	for _, s := range []struct {
		topic string
		ch    chan Event
	}{{"a", a1}, {"a", a2}, {"b", b}} {
		if _, err := m.Subscribe(s.topic, collect(s.ch)); err != nil {
			t.Fatal(err)
		}
	}

	if err := m.Publish(context.Background(), "a", ev("x")); err != nil {
		t.Fatal(err)
	}
	if recv(t, a1).ID != "x" || recv(t, a2).ID != "x" {
		t.Fatal("both subscribers of topic a should receive the event")
	}
	select {
	case e := <-b:
		t.Fatalf("topic b must not receive events for topic a, got %v", e)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRetryableFailureIsRedelivered(t *testing.T) {
	dead := make(chan Event, 4)
	m := newBus(t, Options{
		Retry:      fastRetry,
		DeadLetter: func(_ string, e Event, _ error) { dead <- e },
	})

	var calls atomic.Int32
	done := make(chan Event, 1)
	if _, err := m.Subscribe("t", func(_ context.Context, e Event) error {
		if calls.Add(1) < 3 {
			return apperr.New(apperr.KindUnavailable, "down", "temporarily down")
		}
		done <- e
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.Publish(context.Background(), "t", ev("r1")); err != nil {
		t.Fatal(err)
	}
	recv(t, done)
	if calls.Load() != 3 {
		t.Fatalf("handler calls = %d, want 3", calls.Load())
	}
	select {
	case e := <-dead:
		t.Fatalf("event should not be dead-lettered, got %v", e)
	default:
	}
}

func TestNonRetryableFailureGoesStraightToDeadLetter(t *testing.T) {
	dead := make(chan Event, 4)
	m := newBus(t, Options{
		Retry:      fastRetry,
		DeadLetter: func(_ string, e Event, _ error) { dead <- e },
	})

	var calls atomic.Int32
	if _, err := m.Subscribe("t", func(context.Context, Event) error {
		calls.Add(1)
		return apperr.New(apperr.KindInvalid, "bad", "bad payload")
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.Publish(context.Background(), "t", ev("d1")); err != nil {
		t.Fatal(err)
	}
	if e := recv(t, dead); e.ID != "d1" {
		t.Fatalf("dead-lettered event ID = %q", e.ID)
	}
	if calls.Load() != 1 {
		t.Fatalf("handler calls = %d, want 1", calls.Load())
	}
}

func TestRetriesExhaustedGoesToDeadLetter(t *testing.T) {
	dead := make(chan Event, 4)
	m := newBus(t, Options{
		Retry:      fastRetry,
		DeadLetter: func(_ string, e Event, _ error) { dead <- e },
	})

	var calls atomic.Int32
	if _, err := m.Subscribe("t", func(context.Context, Event) error {
		calls.Add(1)
		return apperr.New(apperr.KindUnavailable, "down", "still down")
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.Publish(context.Background(), "t", ev("x1")); err != nil {
		t.Fatal(err)
	}
	recv(t, dead)
	if calls.Load() != 3 {
		t.Fatalf("handler calls = %d, want 3", calls.Load())
	}
}

func TestPanicIsContainedAndBusContinues(t *testing.T) {
	dead := make(chan Event, 4)
	m := newBus(t, Options{
		Retry:      fastRetry,
		DeadLetter: func(_ string, e Event, _ error) { dead <- e },
	})

	got := make(chan Event, 4)
	if _, err := m.Subscribe("t", func(_ context.Context, e Event) error {
		if e.ID == "bad" {
			panic("boom")
		}
		got <- e
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if err := m.Publish(ctx, "t", ev("bad")); err != nil {
		t.Fatal(err)
	}
	if err := m.Publish(ctx, "t", ev("good")); err != nil {
		t.Fatal(err)
	}
	if e := recv(t, dead); e.ID != "bad" {
		t.Fatalf("dead-lettered event ID = %q, want bad", e.ID)
	}
	if e := recv(t, got); e.ID != "good" {
		t.Fatalf("delivered event ID = %q, want good", e.ID)
	}
}

func TestCloseDrainsQueuedEvents(t *testing.T) {
	gate := make(chan struct{})
	var handled atomic.Int32
	m := newBus(t, Options{QueueSize: 8, Retry: fastRetry})
	if _, err := m.Subscribe("t", func(context.Context, Event) error {
		<-gate
		handled.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"a", "b", "c"} {
		if err := m.Publish(context.Background(), "t", ev(id)); err != nil {
			t.Fatal(err)
		}
	}
	close(gate)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if handled.Load() != 3 {
		t.Fatalf("handled = %d, want 3", handled.Load())
	}
}

func TestPublishAfterCloseFails(t *testing.T) {
	m := newBus(t, Options{})
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	err := m.Publish(context.Background(), "t", ev("late"))
	if apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("Publish() after Close error = %v", err)
	}
	if _, err := m.Subscribe("t", collect(make(chan Event, 1))); apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("Subscribe() after Close error = %v", err)
	}
}

func TestPublishBackpressureHonoursContext(t *testing.T) {
	gate := make(chan struct{})
	m := newBus(t, Options{QueueSize: 1, Retry: fastRetry})
	t.Cleanup(func() { close(gate) })

	if _, err := m.Subscribe("t", func(context.Context, Event) error {
		<-gate
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	bg := context.Background()
	for _, id := range []string{"e1", "e2"} {
		if err := m.Publish(bg, "t", ev(id)); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	err := m.Publish(ctx, "t", ev("e3"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Publish() error = %v, want deadline exceeded", err)
	}
}

func TestSubscriptionCloseStopsDelivery(t *testing.T) {
	m := newBus(t, Options{Retry: fastRetry})
	got := make(chan Event, 4)
	sub, err := m.Subscribe("t", collect(got))
	if err != nil {
		t.Fatal(err)
	}
	if err := sub.Close(); err != nil {
		t.Fatal(err)
	}

	if err := m.Publish(context.Background(), "t", ev("after")); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-got:
		t.Fatalf("closed subscription received %v", e)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestValidation(t *testing.T) {
	m := newBus(t, Options{})
	ctx := context.Background()

	if err := m.Publish(ctx, "", ev("a")); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("empty topic error = %v", err)
	}
	if err := m.Publish(ctx, "t", Event{}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("empty event error = %v", err)
	}
	if _, err := m.Subscribe("", collect(make(chan Event, 1))); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("empty subscribe topic error = %v", err)
	}
	if _, err := m.Subscribe("t", nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("nil handler error = %v", err)
	}
	if _, err := NewMemory(Options{Retry: retry.Policy{MaxAttempts: 2}}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("invalid retry policy error = %v", err)
	}
}
