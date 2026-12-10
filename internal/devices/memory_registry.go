package devices

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// MemoryRegistry is an in-memory Registry for tests and local development.
type MemoryRegistry struct {
	mu   sync.Mutex
	byID map[DeviceID]Device
}

var _ Registry = (*MemoryRegistry)(nil)

// NewMemoryRegistry creates an empty MemoryRegistry.
func NewMemoryRegistry() *MemoryRegistry {
	return &MemoryRegistry{byID: make(map[DeviceID]Device)}
}

// Register implements Registry.
func (m *MemoryRegistry) Register(ctx context.Context, id DeviceID, simulated bool, at time.Time) (Device, error) {
	if err := ctx.Err(); err != nil {
		return Device{}, err
	}
	if err := id.Validate(); err != nil {
		return Device{}, err
	}
	if at.IsZero() {
		return Device{}, apperr.New(apperr.KindInvalid, "device_time_invalid", "the registration time is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.byID[id]; ok {
		return Device{}, apperr.New(apperr.KindConflict, "device_exists", "this device is already registered")
	}
	d := Device{ID: id, Simulated: simulated, CreatedAt: at.UTC()}
	m.byID[id] = d
	return d, nil
}

// Get implements Registry.
func (m *MemoryRegistry) Get(ctx context.Context, id DeviceID) (Device, error) {
	if err := ctx.Err(); err != nil {
		return Device{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	d, ok := m.byID[id]
	if !ok {
		return Device{}, DeviceNotFound()
	}
	return d, nil
}

// Revoke implements Registry.
func (m *MemoryRegistry) Revoke(ctx context.Context, id DeviceID, at time.Time) (Device, error) {
	if err := ctx.Err(); err != nil {
		return Device{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	d, ok := m.byID[id]
	if !ok {
		return Device{}, DeviceNotFound()
	}
	if d.Revoked() {
		return d, nil
	}
	at = at.UTC()
	if at.Before(d.CreatedAt) {
		at = d.CreatedAt
	}
	d.RevokedAt = at
	m.byID[id] = d
	return d, nil
}

// List implements Registry.
func (m *MemoryRegistry) List(ctx context.Context, afterID DeviceID, limit int) ([]Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 1000 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	ids := make([]DeviceID, 0, len(m.byID))
	for id := range m.byID {
		if id > afterID {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}

	out := make([]Device, 0, len(ids))
	for _, id := range ids {
		out = append(out, m.byID[id])
	}
	return out, nil
}
