package commands

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
)

// MemoryStore is an in-memory Store for tests and local development.
type MemoryStore struct {
	mu       sync.Mutex
	nextRow  int64
	counters map[devices.DeviceID]uint64
	rows     []*Command
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{counters: make(map[devices.DeviceID]uint64)}
}

func cloneParams(p map[string]any) map[string]any {
	out := make(map[string]any, len(p))
	for k, v := range p {
		out[k] = v
	}
	return out
}

func (m *MemoryStore) find(id string) *Command {
	for _, c := range m.rows {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// Create implements Store.
func (m *MemoryStore) Create(ctx context.Context, n NewCommand) (Command, error) {
	if err := ctx.Err(); err != nil {
		return Command{}, err
	}
	if !n.Type.Valid() || n.By == "" || n.Device.Validate() != nil || n.Station.IsZero() || !n.Expires.After(n.At) {
		return Command{}, apperr.New(apperr.KindInvalid, "command_invalid", "the command is not valid")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	open := 0
	for _, c := range m.rows {
		if c.Device == n.Device && c.Status.Open() {
			open++
		}
	}
	if n.MaxOpen > 0 && open >= n.MaxOpen {
		return Command{}, QueueFull()
	}

	m.nextRow++
	m.counters[n.Device]++
	c := &Command{
		RowID:       m.nextRow,
		ID:          fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextRow),
		Device:      n.Device,
		Station:     n.Station,
		Seq:         m.counters[n.Device],
		Type:        n.Type,
		Params:      cloneParams(n.Params),
		Status:      StatusPending,
		CreatedBy:   n.By,
		CreatedAt:   n.At.UTC(),
		ExpiresAt:   n.Expires.UTC(),
		NextAttempt: n.At.UTC(),
	}
	m.rows = append(m.rows, c)
	return *c, nil
}

// Get implements Store.
func (m *MemoryStore) Get(ctx context.Context, station stations.StationID, id string) (Command, error) {
	if err := ctx.Err(); err != nil {
		return Command{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.find(id); c != nil && c.Station == station {
		return *c, nil
	}
	return Command{}, NotFound()
}

// List implements Store.
func (m *MemoryStore) List(ctx context.Context, station stations.StationID, beforeRowID int64, limit int) ([]Command, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 500 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 500")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Command
	for i := len(m.rows) - 1; i >= 0; i-- {
		c := m.rows[i]
		if c.Station != station || (beforeRowID > 0 && c.RowID >= beforeRowID) {
			continue
		}
		out = append(out, *c)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// Cancel implements Store.
func (m *MemoryStore) Cancel(ctx context.Context, station stations.StationID, id, _ string, _ time.Time) (Command, error) {
	if err := ctx.Err(); err != nil {
		return Command{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	c := m.find(id)
	if c == nil || c.Station != station {
		return Command{}, NotFound()
	}
	switch {
	case c.Status == StatusCancelled:
		return *c, nil
	case !c.Status.Open():
		return Command{}, NotCancellable()
	}
	c.Status = StatusCancelled
	return *c, nil
}

// Due implements Store.
func (m *MemoryStore) Due(ctx context.Context, now time.Time, limit int) ([]Command, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var due []*Command
	for _, c := range m.rows {
		if c.Status.Open() && !c.NextAttempt.After(now) && c.ExpiresAt.After(now) {
			due = append(due, c)
		}
	}
	slices.SortFunc(due, func(a, b *Command) int {
		if c := a.NextAttempt.Compare(b.NextAttempt); c != 0 {
			return c
		}
		return int(a.RowID - b.RowID)
	})
	if len(due) > limit {
		due = due[:limit]
	}
	out := make([]Command, 0, len(due))
	for _, c := range due {
		out = append(out, *c)
	}
	return out, nil
}

// MarkSent implements Store.
func (m *MemoryStore) MarkSent(_ context.Context, id string, at, nextAttempt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.find(id); c != nil && c.Status.Open() {
		c.Status, c.SentAt, c.NextAttempt = StatusSent, at.UTC(), nextAttempt.UTC()
		c.Attempts++
	}
	return nil
}

// MarkFailed implements Store.
func (m *MemoryStore) MarkFailed(_ context.Context, id string, _ time.Time, detail string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.find(id); c != nil && c.Status.Open() {
		c.Status, c.Detail = StatusFailed, detail
	}
	return nil
}

// ExpireDue implements Store.
func (m *MemoryStore) ExpireDue(_ context.Context, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.rows {
		if c.Status.Open() && !c.ExpiresAt.After(now) {
			c.Status = StatusExpired
			n++
		}
	}
	return n, nil
}

// Ack implements Store.
func (m *MemoryStore) Ack(ctx context.Context, device devices.DeviceID, ack Ack, at time.Time) (Command, bool, error) {
	if err := ctx.Err(); err != nil {
		return Command{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	c := m.find(ack.ID)
	if c == nil || c.Device != device {
		return Command{}, false, NotFound()
	}
	if !c.Status.Open() {
		return *c, false, nil
	}
	switch ack.Status {
	case AckOK:
		c.Status = StatusAcked
	case AckRejected:
		c.Status = StatusRejected
	default:
		c.Status = StatusFailed
	}
	c.AckedAt, c.Detail = at.UTC(), ack.Detail
	return *c, true, nil
}

// PurgeFinishedBefore implements Store.
func (m *MemoryStore) PurgeFinishedBefore(_ context.Context, before time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	m.rows = slices.DeleteFunc(m.rows, func(c *Command) bool {
		if !c.Status.Open() && c.CreatedAt.Before(before) {
			count++
			return true
		}
		return false
	})
	return count, nil
}
