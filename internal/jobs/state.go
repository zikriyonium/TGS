// Package jobs runs the background work of the worker: computing aggregates,
// creating and dropping telemetry partitions and cleaning up dead letters.
package jobs

import (
	"context"
	"sync"
	"time"
)

// State remembers the progress of jobs between runs and restarts, as named
// timestamps.
type State interface {
	Get(ctx context.Context, name string) (value time.Time, found bool, err error)
	Set(ctx context.Context, name string, value time.Time) error
}

// MemoryState is an in-memory State for tests and local runs.
type MemoryState struct {
	mu     sync.Mutex
	values map[string]time.Time
}

var _ State = (*MemoryState)(nil)

// NewMemoryState creates an empty MemoryState.
func NewMemoryState() *MemoryState {
	return &MemoryState{values: make(map[string]time.Time)}
}

// Get implements State.
func (m *MemoryState) Get(_ context.Context, name string) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[name]
	return v, ok, nil
}

// Set implements State.
func (m *MemoryState) Set(_ context.Context, name string, value time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.values[name] = value
	return nil
}

// Locker lets several instances of the worker share work: a job runs only
// where TryLock succeeds.
type Locker interface {
	// TryLock takes the named lock if it is free. acquired is false when
	// another holder has it. release must be called when the work is done.
	TryLock(ctx context.Context, name string) (release func(), acquired bool, err error)
}

// MemoryLocker is an in-process Locker for tests.
type MemoryLocker struct {
	mu   sync.Mutex
	held map[string]bool
}

var _ Locker = (*MemoryLocker)(nil)

// NewMemoryLocker creates a MemoryLocker with no lock held.
func NewMemoryLocker() *MemoryLocker {
	return &MemoryLocker{held: make(map[string]bool)}
}

// TryLock implements Locker.
func (m *MemoryLocker) TryLock(_ context.Context, name string) (func(), bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held[name] {
		return nil, false, nil
	}
	m.held[name] = true
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.held, name)
	}, true, nil
}
