package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

// MemoryReader is an in-memory Reader for tests and local development.
type MemoryReader struct {
	mu         sync.RWMutex
	stations   []stations.Station
	latest     map[stations.StationID]telemetry.Sample
	complete   map[stations.StationID]float64
	aggregates map[aggKey][]telemetry.Aggregate
}

type aggKey struct {
	station stations.StationID
	gran    timeseries.Granularity
}

var _ Reader = (*MemoryReader)(nil)

// NewMemoryReader creates an empty MemoryReader.
func NewMemoryReader() *MemoryReader {
	return &MemoryReader{
		latest:     make(map[stations.StationID]telemetry.Sample),
		complete:   make(map[stations.StationID]float64),
		aggregates: make(map[aggKey][]telemetry.Aggregate),
	}
}

// AddStation adds a station.
func (m *MemoryReader) AddStation(st stations.Station) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stations = append(m.stations, st)
}

// SetLatest sets the newest sample of a station.
func (m *MemoryReader) SetLatest(id stations.StationID, s telemetry.Sample) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.latest[id] = s.Clone()
}

// SetCompleteness sets the 24-hour completeness of a station.
func (m *MemoryReader) SetCompleteness(id stations.StationID, v float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.complete[id] = v
}

// SetHistory sets the aggregates of a station for one granularity.
func (m *MemoryReader) SetHistory(id stations.StationID, g timeseries.Granularity, aggs []telemetry.Aggregate) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.aggregates[aggKey{station: id, gran: g}] = slices.Clone(aggs)
}

// ListStations implements Reader.
func (m *MemoryReader) ListStations(_ context.Context, scope StationScope, afterCode string, limit int) ([]stations.Station, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	allowed := make(map[stations.StationID]bool, len(scope.IDs))
	for _, id := range scope.IDs {
		allowed[id] = true
	}
	var out []stations.Station
	for _, st := range m.stations {
		if (scope.All || allowed[st.ID]) && string(st.Code) > afterCode {
			out = append(out, st)
		}
	}
	slices.SortFunc(out, func(a, b stations.Station) int { return strings.Compare(string(a.Code), string(b.Code)) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// GetStation implements Reader.
func (m *MemoryReader) GetStation(_ context.Context, id stations.StationID) (stations.Station, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, st := range m.stations {
		if st.ID == id {
			return st, nil
		}
	}
	return stations.Station{}, apperr.New(apperr.KindNotFound, "station_not_found", "station not found")
}

// LatestSample implements Reader.
func (m *MemoryReader) LatestSample(_ context.Context, id stations.StationID) (telemetry.Sample, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.latest[id]
	if !ok {
		return telemetry.Sample{}, apperr.New(apperr.KindNotFound, "reading_not_found", "this station has not reported yet")
	}
	return s.Clone(), nil
}

// Completeness24h implements Reader.
func (m *MemoryReader) Completeness24h(_ context.Context, id stations.StationID, _ time.Time) (float64, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.complete[id]
	return v, ok, nil
}

// History implements Reader.
func (m *MemoryReader) History(_ context.Context, id stations.StationID, g timeseries.Granularity, from, to time.Time, limit int) ([]telemetry.Aggregate, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var out []telemetry.Aggregate
	for _, a := range m.aggregates[aggKey{station: id, gran: g}] {
		if !a.Start.Before(from) && a.Start.Before(to) {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b telemetry.Aggregate) int { return a.Start.Compare(b.Start) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

type pushEntry struct {
	id        string
	subject   string
	token     string
	createdAt time.Time
}

// MemoryPushTokens is an in-memory PushTokens for tests and local development.
type MemoryPushTokens struct {
	mu      sync.Mutex
	next    int
	entries []pushEntry
}

var _ PushTokens = (*MemoryPushTokens)(nil)

// NewMemoryPushTokens creates an empty MemoryPushTokens.
func NewMemoryPushTokens() *MemoryPushTokens {
	return &MemoryPushTokens{}
}

// Register implements PushTokens.
func (m *MemoryPushTokens) Register(_ context.Context, subject, token, _ string) (PushRegistration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, e := range m.entries {
		if e.subject == subject && e.token == token {
			return PushRegistration{ID: e.id, CreatedAt: e.createdAt}, nil
		}
	}
	m.entries = slices.DeleteFunc(m.entries, func(e pushEntry) bool { return e.token == token && e.subject != subject })

	count := 0
	for _, e := range m.entries {
		if e.subject == subject {
			count++
		}
	}
	if count >= 20 {
		return PushRegistration{}, apperr.New(apperr.KindInvalid, "push_token_limit_reached", "too many push tokens are registered for this user")
	}

	m.next++
	e := pushEntry{
		id:        fmt.Sprintf("00000000-0000-4000-8000-%012d", m.next),
		subject:   subject,
		token:     token,
		createdAt: time.Now().UTC(),
	}
	m.entries = append(m.entries, e)
	return PushRegistration{ID: e.id, CreatedAt: e.createdAt}, nil
}

// Delete implements PushTokens.
func (m *MemoryPushTokens) Delete(_ context.Context, subject, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, e := range m.entries {
		if e.id == id && e.subject == subject {
			m.entries = slices.Delete(m.entries, i, i+1)
			return nil
		}
	}
	return apperr.New(apperr.KindNotFound, "push_token_not_found", "push token not found")
}

// MemoryAlerts is an in-memory AlertSource for tests.
type MemoryAlerts struct {
	mu    sync.Mutex
	items []Alert
}

var _ AlertSource = (*MemoryAlerts)(nil)

// Add stores an alert.
func (m *MemoryAlerts) Add(a Alert) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = append(m.items, a)
}

// List implements AlertSource.
func (m *MemoryAlerts) List(_ context.Context, id stations.StationID, activeOnly bool, limit int, before time.Time) ([]Alert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Alert
	for _, a := range m.items {
		if a.StationID != id.String() || (activeOnly && a.ClearedAt != nil) {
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
