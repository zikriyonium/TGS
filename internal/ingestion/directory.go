package ingestion

import (
	"context"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

// DeviceInfo is what ingestion needs to know about a registered device.
type DeviceInfo struct {
	Simulated bool
	Revoked   bool
}

// Directory looks devices up in the registry. Lookup returns an
// apperr.KindNotFound error for a device that is not registered.
type Directory interface {
	Lookup(ctx context.Context, id devices.DeviceID) (DeviceInfo, error)
}

func errNotRegistered() error {
	return apperr.New(apperr.KindNotFound, "device_not_registered", "the device is not registered")
}

// MemoryDirectory is an in-memory Directory for tests and local runs.
type MemoryDirectory struct {
	mu   sync.RWMutex
	byID map[devices.DeviceID]DeviceInfo
}

var _ Directory = (*MemoryDirectory)(nil)

// NewMemoryDirectory creates an empty MemoryDirectory.
func NewMemoryDirectory() *MemoryDirectory {
	return &MemoryDirectory{byID: make(map[devices.DeviceID]DeviceInfo)}
}

// Register adds or replaces a device.
func (m *MemoryDirectory) Register(id devices.DeviceID, simulated bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byID[id] = DeviceInfo{Simulated: simulated}
}

// Revoke marks a registered device as revoked.
func (m *MemoryDirectory) Revoke(id devices.DeviceID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := m.byID[id]
	info.Revoked = true
	m.byID[id] = info
}

// Lookup returns the registration of a device.
func (m *MemoryDirectory) Lookup(_ context.Context, id devices.DeviceID) (DeviceInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	info, ok := m.byID[id]
	if !ok {
		return DeviceInfo{}, errNotRegistered()
	}
	return info, nil
}

type cacheEntry struct {
	info    DeviceInfo
	expires time.Time
}

// CachedDirectory remembers successful lookups for a short time so that a
// busy device does not cause one database query per message. Failed lookups
// are never cached. A revocation therefore takes effect after at most ttl.
type CachedDirectory struct {
	inner Directory
	clk   clock.Clock
	ttl   time.Duration
	max   int

	mu      sync.Mutex
	entries map[devices.DeviceID]cacheEntry
}

var _ Directory = (*CachedDirectory)(nil)

// NewCachedDirectory wraps inner. At most maxEntries devices are remembered;
// when the limit is reached the cache is emptied. A nil clk uses the system
// clock.
func NewCachedDirectory(inner Directory, clk clock.Clock, ttl time.Duration, maxEntries int) (*CachedDirectory, error) {
	if inner == nil {
		return nil, apperr.New(apperr.KindInvalid, "ingestion_config_invalid", "directory must not be nil")
	}
	if ttl <= 0 || maxEntries < 1 {
		return nil, apperr.New(apperr.KindInvalid, "ingestion_config_invalid", "cache TTL and size must be positive")
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &CachedDirectory{inner: inner, clk: clk, ttl: ttl, max: maxEntries, entries: make(map[devices.DeviceID]cacheEntry)}, nil
}

// Lookup returns the registration of a device, from the cache when possible.
func (c *CachedDirectory) Lookup(ctx context.Context, id devices.DeviceID) (DeviceInfo, error) {
	now := c.clk.Now()

	c.mu.Lock()
	if e, ok := c.entries[id]; ok && now.Before(e.expires) {
		c.mu.Unlock()
		return e.info, nil
	}
	c.mu.Unlock()

	info, err := c.inner.Lookup(ctx, id)
	if err != nil {
		return DeviceInfo{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.max {
		c.entries = make(map[devices.DeviceID]cacheEntry)
	}
	c.entries[id] = cacheEntry{info: info, expires: now.Add(c.ttl)}
	return info, nil
}
