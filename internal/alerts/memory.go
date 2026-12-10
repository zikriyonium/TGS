package alerts

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// MemoryStore is an in-memory Store for tests and local development.
type MemoryStore struct {
	mu     sync.Mutex
	next   int
	alerts []Alert
	events []Event
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{}
}

// Events returns the recorded events in order.
func (m *MemoryStore) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.events)
}

func (m *MemoryStore) record(a Alert, kind string, at time.Time) {
	m.events = append(m.events, Event{AlertID: a.ID, Kind: kind, Severity: a.Severity, Value: a.Value, Simulated: a.Simulated, At: at})
}

func (m *MemoryStore) find(id string) int {
	for i := range m.alerts {
		if m.alerts[i].ID == id {
			return i
		}
	}
	return -1
}

// FindOpen implements Store.
func (m *MemoryStore) FindOpen(ctx context.Context, station stations.StationID, metric telemetry.Metric, direction Direction) (Alert, bool, error) {
	if err := ctx.Err(); err != nil {
		return Alert{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, a := range m.alerts {
		if a.Station == station && a.Metric == metric && a.Direction == direction && a.Open() {
			return a, true, nil
		}
	}
	return Alert{}, false, nil
}

// Raise implements Store.
func (m *MemoryStore) Raise(ctx context.Context, n NewAlert) (Alert, error) {
	if err := ctx.Err(); err != nil {
		return Alert{}, err
	}
	if err := n.Validate(); err != nil {
		return Alert{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var latest time.Time
	for _, a := range m.alerts {
		if a.Station != n.Station {
			continue
		}
		if a.Open() && a.Metric == n.Metric && a.Direction == n.Direction {
			return Alert{}, apperr.New(apperr.KindConflict, "alert_exists", "an alert is already open for this metric")
		}
		if a.RaisedAt.After(latest) {
			latest = a.RaisedAt
		}
	}

	at := n.At.UTC().Truncate(time.Microsecond)
	if !latest.IsZero() {
		if floor := latest.Add(time.Microsecond); at.Before(floor) {
			at = floor
		}
	}

	m.next++
	a := Alert{
		ID:        fmt.Sprintf("00000000-0000-4000-8000-%012d", m.next),
		Station:   n.Station,
		Device:    n.Device,
		Metric:    n.Metric,
		Direction: n.Direction,
		Severity:  n.Severity,
		Value:     n.Value,
		Limit:     n.Limit,
		Simulated: n.Simulated,
		RaisedAt:  at,
		UpdatedAt: at,
	}
	m.alerts = append(m.alerts, a)
	m.record(a, EventRaised, at)
	return a, nil
}

// Update implements Store.
func (m *MemoryStore) Update(ctx context.Context, id string, severity Severity, limit, value float64, at time.Time) (Alert, error) {
	if err := ctx.Err(); err != nil {
		return Alert{}, err
	}
	if !severity.Valid() || !finite(limit) || !finite(value) {
		return Alert{}, apperr.New(apperr.KindInvalid, "alert_invalid", "the severity, limit and value are not valid")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	i := m.find(id)
	if i < 0 {
		return Alert{}, NotFound()
	}
	a := m.alerts[i]
	if !a.Open() {
		return Alert{}, apperr.New(apperr.KindConflict, "alert_cleared", "the alert has already cleared")
	}

	before := a.Severity
	at = at.UTC().Truncate(time.Microsecond)
	if at.Before(a.RaisedAt) {
		at = a.RaisedAt
	}
	a.Severity, a.Limit, a.Value, a.UpdatedAt = severity, limit, value, at
	m.alerts[i] = a

	switch {
	case severity.Rank() > before.Rank():
		m.record(a, EventEscalated, at)
	case severity.Rank() < before.Rank():
		m.record(a, EventDeescalated, at)
	}
	return a, nil
}

// Clear implements Store.
func (m *MemoryStore) Clear(ctx context.Context, id string, value float64, at time.Time) (Alert, error) {
	if err := ctx.Err(); err != nil {
		return Alert{}, err
	}
	if !finite(value) {
		return Alert{}, apperr.New(apperr.KindInvalid, "alert_invalid", "the value must be a finite number")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	i := m.find(id)
	if i < 0 {
		return Alert{}, NotFound()
	}
	a := m.alerts[i]
	if !a.Open() {
		return a, nil
	}

	at = at.UTC().Truncate(time.Microsecond)
	if at.Before(a.RaisedAt) {
		at = a.RaisedAt
	}
	a.ClearedAt, a.UpdatedAt, a.Value = at, at, value
	m.alerts[i] = a
	m.record(a, EventCleared, at)
	return a, nil
}

// Acknowledge implements Store.
func (m *MemoryStore) Acknowledge(ctx context.Context, station stations.StationID, id, by string, at time.Time) (Alert, error) {
	if err := ctx.Err(); err != nil {
		return Alert{}, err
	}
	if by == "" || len(by) > 255 {
		return Alert{}, apperr.New(apperr.KindInvalid, "alert_invalid", "the person acknowledging must be identified")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	i := m.find(id)
	if i < 0 || m.alerts[i].Station != station {
		return Alert{}, NotFound()
	}
	a := m.alerts[i]
	if !a.AcknowledgedAt.IsZero() {
		return a, nil
	}

	at = at.UTC().Truncate(time.Microsecond)
	a.AcknowledgedAt, a.AcknowledgedBy = at, by
	m.alerts[i] = a
	m.record(a, EventAcknowledged, at)
	return a, nil
}

// List implements Store.
func (m *MemoryStore) List(ctx context.Context, station stations.StationID, activeOnly bool, limit int, before time.Time) ([]Alert, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 1000 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Alert
	for _, a := range m.alerts {
		if a.Station != station || (activeOnly && !a.Open()) {
			continue
		}
		if !before.IsZero() && !a.RaisedAt.Before(before) {
			continue
		}
		out = append(out, a)
	}
	slices.SortFunc(out, func(a, b Alert) int { return b.RaisedAt.Compare(a.RaisedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
