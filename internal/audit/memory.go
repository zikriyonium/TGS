package audit

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// MemoryStore is an in-memory Store, Reader and Purger for tests and local
// development.
type MemoryStore struct {
	mu   sync.Mutex
	next int64
	rows []Record
}

var (
	_ Store  = (*MemoryStore)(nil)
	_ Reader = (*MemoryStore)(nil)
	_ Purger = (*MemoryStore)(nil)
)

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Insert implements Store.
func (m *MemoryStore) Insert(ctx context.Context, events []Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, e := range events {
		if err := e.Validate(); err != nil {
			return err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range events {
		m.next++
		e.At = e.At.UTC()
		details := make(map[string]string, len(e.Details))
		for k, v := range e.Details {
			details[k] = v
		}
		e.Details = details
		m.rows = append(m.rows, Record{Event: e, ID: m.next})
	}
	return nil
}

func (f Filter) matches(r Record) bool {
	switch {
	case f.Station != "" && r.Station != f.Station:
		return false
	case f.Actor != "" && r.Actor != f.Actor:
		return false
	case f.Action != "" && r.Action != f.Action:
		return false
	case f.Subject != "" && r.Subject != f.Subject:
		return false
	case !f.From.IsZero() && r.At.Before(f.From):
		return false
	case !f.To.IsZero() && !r.At.Before(f.To):
		return false
	}
	return true
}

// List implements Reader.
func (m *MemoryStore) List(ctx context.Context, f Filter, beforeID int64, limit int) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 500 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 500")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Record
	for i := len(m.rows) - 1; i >= 0; i-- {
		r := m.rows[i]
		if (beforeID > 0 && r.ID >= beforeID) || !f.matches(r) {
			continue
		}
		out = append(out, r)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// PurgeBefore implements Purger.
func (m *MemoryStore) PurgeBefore(ctx context.Context, before time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	m.rows = slices.DeleteFunc(m.rows, func(r Record) bool {
		if r.At.Before(before) {
			count++
			return true
		}
		return false
	})
	return count, nil
}

// Records returns a copy of every stored record, oldest first.
func (m *MemoryStore) Records() []Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows)
}
