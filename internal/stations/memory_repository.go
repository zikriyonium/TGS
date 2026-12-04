package stations

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// MemoryRepository is an in-memory Repository for tests and the simulator.
// It enforces the same rules as the database schema, except that it does not
// require a device to be registered before it is bound.
type MemoryRepository struct {
	mu       sync.RWMutex
	byID     map[StationID]Station
	byCode   map[StationCode]StationID
	bindings []Binding
}

var _ Repository = (*MemoryRepository)(nil)

// NewMemoryRepository creates an empty MemoryRepository.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{
		byID:   make(map[StationID]Station),
		byCode: make(map[StationCode]StationID),
	}
}

// Create stores a new station.
func (m *MemoryRepository) Create(ctx context.Context, s Station) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.Validate(); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.byID[s.ID]; ok {
		return apperr.New(apperr.KindConflict, "station_exists", "station already exists")
	}
	if _, ok := m.byCode[s.Code]; ok {
		return apperr.New(apperr.KindConflict, "station_code_taken", "station code is already in use")
	}
	if s.ClosedAt.IsZero() {
		for _, other := range m.byID {
			if other.ClosedAt.IsZero() && sameName(other, s) {
				return apperr.New(apperr.KindConflict, "station_name_taken",
					"another open station in this district already has this name")
			}
		}
	}

	m.byID[s.ID] = s
	m.byCode[s.Code] = s.ID
	return nil
}

// GetByID returns the station with the given ID.
func (m *MemoryRepository) GetByID(ctx context.Context, id StationID) (Station, error) {
	if err := ctx.Err(); err != nil {
		return Station{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	s, ok := m.byID[id]
	if !ok {
		return Station{}, errStationNotFound()
	}
	return s, nil
}

// GetByCode returns the station with the given code.
func (m *MemoryRepository) GetByCode(ctx context.Context, code StationCode) (Station, error) {
	if err := ctx.Err(); err != nil {
		return Station{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	id, ok := m.byCode[code]
	if !ok {
		return Station{}, errStationNotFound()
	}
	return m.byID[id], nil
}

// Close closes a station and its open binding.
func (m *MemoryRepository) Close(ctx context.Context, id StationID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.byID[id]
	if !ok {
		return errStationNotFound()
	}
	if !s.ClosedAt.IsZero() {
		return apperr.New(apperr.KindConflict, "station_already_closed", "station is already closed")
	}
	if !at.After(s.CreatedAt) {
		return apperr.New(apperr.KindInvalid, "station_close_time_invalid", "close time must be after the station was created")
	}

	updated := slices.Clone(m.bindings)
	if _, err := closeOpen(updated, id, at); err != nil {
		return err
	}
	s.ClosedAt = at
	m.byID[id] = s
	m.bindings = updated
	return nil
}

// BindDevice adds a binding.
func (m *MemoryRepository) BindDevice(ctx context.Context, b Binding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	s, err := m.openStation(b.StationID)
	if err != nil {
		return err
	}
	if b.From.Before(s.CreatedAt) {
		return apperr.New(apperr.KindInvalid, "binding_before_station", "a binding cannot start before its station was created")
	}

	next := append(slices.Clone(m.bindings), b)
	if err := ValidateBindings(next); err != nil {
		return err
	}
	m.bindings = next
	return nil
}

// ReplaceDevice swaps the device installed at a station.
func (m *MemoryRepository) ReplaceDevice(ctx context.Context, id StationID, device devices.DeviceID, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := device.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, err := m.openStation(id); err != nil {
		return err
	}
	for _, b := range m.bindings {
		if b.StationID == id && b.To.IsZero() && b.DeviceID == device {
			return apperr.New(apperr.KindConflict, "device_already_bound", "this device is already bound to the station")
		}
	}

	updated := slices.Clone(m.bindings)
	found, err := closeOpen(updated, id, at)
	if err != nil {
		return err
	}
	if !found {
		return apperr.New(apperr.KindNotFound, "binding_not_found", "the station has no active device to replace")
	}

	updated = append(updated, Binding{StationID: id, DeviceID: device, From: at})
	if err := ValidateBindings(updated); err != nil {
		return err
	}
	m.bindings = updated
	return nil
}

// Bindings returns the station's bindings ordered by start time.
func (m *MemoryRepository) Bindings(ctx context.Context, id StationID) ([]Binding, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	if _, ok := m.byID[id]; !ok {
		return nil, errStationNotFound()
	}
	out := make([]Binding, 0)
	for _, b := range m.bindings {
		if b.StationID == id {
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(x, y Binding) int { return x.From.Compare(y.From) })
	return out, nil
}

// StationForDevice returns the station the device served at time when.
func (m *MemoryRepository) StationForDevice(ctx context.Context, device devices.DeviceID, when time.Time) (StationID, error) {
	if err := ctx.Err(); err != nil {
		return StationID{}, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	for _, b := range m.bindings {
		if b.DeviceID == device && b.ActiveAt(when) {
			return b.StationID, nil
		}
	}
	return StationID{}, apperr.New(apperr.KindNotFound, "binding_not_found", "no station is bound to this device at that time")
}

// openStation returns the station if it exists and is open. The caller must
// hold the lock.
func (m *MemoryRepository) openStation(id StationID) (Station, error) {
	s, ok := m.byID[id]
	if !ok {
		return Station{}, errStationNotFound()
	}
	if !s.ClosedAt.IsZero() {
		return Station{}, apperr.New(apperr.KindConflict, "station_closed", "station is closed")
	}
	return s, nil
}

// closeOpen ends every open binding of the station at time at. It reports
// whether there was one.
func closeOpen(list []Binding, id StationID, at time.Time) (bool, error) {
	found := false
	for i := range list {
		if list[i].StationID != id || !list[i].To.IsZero() {
			continue
		}
		if !at.After(list[i].From) {
			return false, apperr.New(apperr.KindInvalid, "binding_close_time_invalid",
				"close time must be after the binding started")
		}
		list[i].To = at
		found = true
	}
	return found, nil
}

func sameName(a, b Station) bool {
	return a.District == b.District && a.State == b.State && strings.EqualFold(a.Name, b.Name)
}

func errStationNotFound() error {
	return apperr.New(apperr.KindNotFound, "station_not_found", "station not found")
}
