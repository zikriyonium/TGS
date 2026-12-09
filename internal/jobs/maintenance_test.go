package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

var maintNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

type fakePartitions struct {
	ensureFrom time.Time
	ensureDays int
	dropCutoff time.Time
	dropCalls  int
	err        error
}

func (f *fakePartitions) EnsurePartitions(_ context.Context, from time.Time, days int) (int, error) {
	f.ensureFrom, f.ensureDays = from, days
	return 3, f.err
}

func (f *fakePartitions) DropPartitionsBefore(_ context.Context, cutoff time.Time) (int, error) {
	f.dropCalls++
	f.dropCutoff = cutoff
	return 2, f.err
}

type fakePurger struct {
	before time.Time
	calls  int
}

func (f *fakePurger) PurgeBefore(_ context.Context, before time.Time) (int, error) {
	f.calls++
	f.before = before
	return 5, nil
}

func TestEnsurePartitionsJob(t *testing.T) {
	store := &fakePartitions{}
	job, err := EnsurePartitionsJob(store, clock.NewFake(maintNow), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := job(bg); err != nil {
		t.Fatalf("job error = %v", err)
	}
	if !store.ensureFrom.Equal(maintNow) || store.ensureDays != 8 {
		t.Fatalf("EnsurePartitions(%v, %d); want today and the next 7 days (8 days)", store.ensureFrom, store.ensureDays)
	}

	failing := &fakePartitions{err: apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")}
	job, err = EnsurePartitionsJob(failing, clock.NewFake(maintNow), 7, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := job(bg); apperr.CodeOf(err) != "db_down" {
		t.Fatalf("a store error must be returned, got %v", err)
	}

	for _, days := range []int{0, -1, 31} {
		if _, err := EnsurePartitionsJob(store, nil, days, nil); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("days ahead %d: err = %v, want invalid", days, err)
		}
	}
	if _, err := EnsurePartitionsJob(nil, nil, 7, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("nil store: err = %v, want invalid", err)
	}
}

func TestRetentionJobDropsOnlyWhatAggregationHasProcessed(t *testing.T) {
	store := &fakePartitions{}
	state := NewMemoryState()
	job, err := RetentionJob(store, state, clock.NewFake(maintNow), 14, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := job(bg); apperr.CodeOf(err) != "retention_blocked" || store.dropCalls != 0 {
		t.Fatalf("without aggregation progress: err = %v, drops = %d; want retention_blocked and no drops", err, store.dropCalls)
	}

	if err := state.Set(bg, KeyLastClosedHour, time.Date(2026, 11, 20, 0, 30, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := job(bg); apperr.CodeOf(err) != "retention_blocked" || store.dropCalls != 0 {
		t.Fatalf("aggregation is behind the cutoff: err = %v, drops = %d", err, store.dropCalls)
	}

	if err := state.Set(bg, KeyLastClosedHour, time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if err := job(bg); err != nil {
		t.Fatalf("job error = %v", err)
	}
	want := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	if store.dropCalls != 1 || !store.dropCutoff.Equal(want) {
		t.Fatalf("drops = %d, cutoff = %v; want 1 drop before %v", store.dropCalls, store.dropCutoff, want)
	}
}

func TestRetentionJobValidation(t *testing.T) {
	store, state := &fakePartitions{}, NewMemoryState()
	for _, days := range []int{0, -1, 91} {
		if _, err := RetentionJob(store, state, nil, days, nil); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("window %d days: err = %v, want invalid", days, err)
		}
	}
	if _, err := RetentionJob(nil, state, nil, 14, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("nil store: err = %v", err)
	}
	if _, err := RetentionJob(store, nil, nil, 14, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("nil state: err = %v", err)
	}
}

func TestDeadLetterPurgeJob(t *testing.T) {
	purger := &fakePurger{}
	job, err := DeadLetterPurgeJob(purger, clock.NewFake(maintNow), 30*24*time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := job(bg); err != nil {
		t.Fatal(err)
	}
	if want := maintNow.Add(-30 * 24 * time.Hour); purger.calls != 1 || !purger.before.Equal(want) {
		t.Fatalf("PurgeBefore(%v) called %d times; want %v once", purger.before, purger.calls, want)
	}

	if _, err := DeadLetterPurgeJob(purger, nil, time.Hour, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("retention under 24 hours: err = %v, want invalid", err)
	}
	if _, err := DeadLetterPurgeJob(nil, nil, 48*time.Hour, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("nil purger: err = %v, want invalid", err)
	}
}
