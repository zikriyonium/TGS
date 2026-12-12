package notify

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// EventRow is an alert event as the MemoryStore keeps it.
type EventRow struct {
	ID          int64
	Kind        string
	At          time.Time
	AlertID     string
	StationID   string
	StationName string
	Metric      telemetry.Metric
	Direction   alerts.Direction
	Severity    alerts.Severity
	Value       float64
	Simulated   bool
}

// TokenRow is a push token as the MemoryStore keeps it.
type TokenRow struct {
	ID    string
	Value string
}

// NotificationView is what a test can see of a notification.
type NotificationView struct {
	ID        int64
	TokenID   string
	Status    string
	Attempts  int
	LastError string
}

type memNotification struct {
	id        int64
	event     EventRow
	token     TokenRow
	status    string
	attempts  int
	next      time.Time
	lastError string
	finished  time.Time
}

// MemoryStore is an in-memory Store for tests. Tests add alert events and the
// recipients of stations by hand.
type MemoryStore struct {
	mu            sync.Mutex
	nextEvent     int64
	nextNotif     int64
	events        []EventRow
	processed     map[int64]bool
	recipients    map[string][]TokenRow
	notifications []*memNotification
	removed       []string
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{processed: make(map[int64]bool), recipients: make(map[string][]TokenRow)}
}

// AddRecipient registers a device of a farmer or station admin of a station.
func (m *MemoryStore) AddRecipient(stationID string, t TokenRow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recipients[stationID] = append(m.recipients[stationID], t)
}

// AddEvent stores an alert event and returns its ID.
func (m *MemoryStore) AddEvent(e EventRow) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextEvent++
	e.ID = m.nextEvent
	m.events = append(m.events, e)
	return e.ID
}

// Notifications returns the notifications in the order they were created.
func (m *MemoryStore) Notifications() []NotificationView {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]NotificationView, 0, len(m.notifications))
	for _, n := range m.notifications {
		out = append(out, NotificationView{ID: n.id, TokenID: n.token.ID, Status: n.status, Attempts: n.attempts, LastError: n.lastError})
	}
	return out
}

// RemovedTokens returns the IDs of the tokens that were deleted.
func (m *MemoryStore) RemovedTokens() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.removed)
}

// FanOut implements Store.
func (m *MemoryStore) FanOut(ctx context.Context, now time.Time, maxAge time.Duration, limit int) (FanOutResult, error) {
	if err := ctx.Err(); err != nil {
		return FanOutResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var res FanOutResult
	for _, e := range m.events {
		if res.Events >= limit {
			break
		}
		if e.Simulated || m.processed[e.ID] {
			continue
		}
		m.processed[e.ID] = true
		res.Events++

		switch {
		case now.Sub(e.At) > maxAge:
			res.Expired++
		case Notifies(e.Kind):
			for _, tok := range m.recipients[e.StationID] {
				m.nextNotif++
				m.notifications = append(m.notifications, &memNotification{
					id: m.nextNotif, event: e, token: tok, status: StatusPending, next: now,
				})
				res.Queued++
			}
		}
	}
	return res, nil
}

// Due implements Store.
func (m *MemoryStore) Due(ctx context.Context, now time.Time, limit int) ([]Pending, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var due []*memNotification
	for _, n := range m.notifications {
		if n.status == StatusPending && !n.next.After(now) {
			due = append(due, n)
		}
	}
	slices.SortFunc(due, func(a, b *memNotification) int {
		if c := a.next.Compare(b.next); c != 0 {
			return c
		}
		return int(a.id - b.id)
	})
	if len(due) > limit {
		due = due[:limit]
	}

	out := make([]Pending, 0, len(due))
	for _, n := range due {
		out = append(out, Pending{
			ID: n.id, Token: n.token.Value, TokenID: n.token.ID, Attempts: n.attempts,
			EventKind: n.event.Kind, EventAt: n.event.At, AlertID: n.event.AlertID,
			StationID: n.event.StationID, StationName: n.event.StationName, Metric: n.event.Metric,
			Direction: n.event.Direction, Severity: n.event.Severity, Value: n.event.Value,
		})
	}
	return out, nil
}

func (m *MemoryStore) find(id int64) *memNotification {
	for _, n := range m.notifications {
		if n.id == id {
			return n
		}
	}
	return nil
}

// MarkSent implements Store.
func (m *MemoryStore) MarkSent(_ context.Context, id int64, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.find(id); n != nil && n.status == StatusPending {
		n.status, n.attempts, n.finished, n.lastError = StatusSent, n.attempts+1, at, ""
	}
	return nil
}

// MarkRetry implements Store.
func (m *MemoryStore) MarkRetry(_ context.Context, id int64, nextAttempt time.Time, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.find(id); n != nil && n.status == StatusPending {
		n.attempts++
		n.next, n.lastError = nextAttempt, reason
	}
	return nil
}

// MarkFailed implements Store.
func (m *MemoryStore) MarkFailed(_ context.Context, id int64, at time.Time, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.find(id); n != nil && n.status == StatusPending {
		n.status, n.attempts, n.finished, n.lastError = StatusFailed, n.attempts+1, at, reason
	}
	return nil
}

// DeleteToken implements Store.
func (m *MemoryStore) DeleteToken(_ context.Context, tokenID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.removed = append(m.removed, tokenID)
	m.notifications = slices.DeleteFunc(m.notifications, func(n *memNotification) bool { return n.token.ID == tokenID })
	for station, tokens := range m.recipients {
		m.recipients[station] = slices.DeleteFunc(tokens, func(t TokenRow) bool { return t.ID == tokenID })
	}
	return nil
}

// PurgeFinishedBefore implements Store.
func (m *MemoryStore) PurgeFinishedBefore(_ context.Context, before time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	m.notifications = slices.DeleteFunc(m.notifications, func(n *memNotification) bool {
		if n.status != StatusPending && n.finished.Before(before) {
			count++
			return true
		}
		return false
	})
	return count, nil
}
