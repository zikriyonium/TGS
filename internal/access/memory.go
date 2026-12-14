package access

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/identity/keycloakadmin"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
)

type memRow struct {
	access  Access
	revoked bool
}

// MemoryStore is an in-memory Store for tests and local development.
type MemoryStore struct {
	mu    sync.Mutex
	known map[stations.StationID]bool
	next  int64
	rows  []*memRow
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore creates an empty store. If known stations are given, a grant
// for any other station is refused (as the database does with its foreign
// key).
func NewMemoryStore(known ...stations.StationID) *MemoryStore {
	m := &MemoryStore{known: make(map[stations.StationID]bool)}
	for _, id := range known {
		m.known[id] = true
	}
	return m
}

func notFound() error {
	return apperr.New(apperr.KindNotFound, "farmer_access_not_found", "farmer access not found")
}

// Grant implements Store.
func (m *MemoryStore) Grant(ctx context.Context, station stations.StationID, subject, _ string, at time.Time) (Access, bool, error) {
	if err := ctx.Err(); err != nil {
		return Access{}, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.known) > 0 && !m.known[station] {
		return Access{}, false, apperr.New(apperr.KindNotFound, "station_not_found", "station not found")
	}
	for _, r := range m.rows {
		if !r.revoked && r.access.Station == station && r.access.Subject == subject {
			return r.access, false, nil
		}
	}
	m.next++
	a := Access{ID: strconv.FormatInt(m.next, 10), Subject: subject, Station: station, GrantedAt: at.UTC()}
	m.rows = append(m.rows, &memRow{access: a})
	return a, true, nil
}

// Revoke implements Store.
func (m *MemoryStore) Revoke(ctx context.Context, station stations.StationID, id, _ string, _ time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, r := range m.rows {
		if r.access.ID == id && r.access.Station == station {
			r.revoked = true
			return nil
		}
	}
	return notFound()
}

// List implements Store.
func (m *MemoryStore) List(ctx context.Context, station stations.StationID, afterID string, limit int) ([]Access, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > MaxListLimit {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to "+strconv.Itoa(MaxListLimit))
	}
	var after int64
	if afterID != "" {
		n, err := strconv.ParseInt(afterID, 10, 64)
		if err != nil || n < 0 {
			return nil, apperr.New(apperr.KindInvalid, "cursor_invalid", "the cursor is not valid")
		}
		after = n
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Access
	for _, r := range m.rows {
		id, _ := strconv.ParseInt(r.access.ID, 10, 64)
		if r.revoked || r.access.Station != station || id <= after {
			continue
		}
		out = append(out, r.access)
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

// MemoryDirectory is an in-memory Directory for tests and local development.
type MemoryDirectory struct {
	mu      sync.Mutex
	byEmail map[string]keycloakadmin.User
}

var _ Directory = (*MemoryDirectory)(nil)

// NewMemoryDirectory creates an empty directory.
func NewMemoryDirectory() *MemoryDirectory {
	return &MemoryDirectory{byEmail: make(map[string]keycloakadmin.User)}
}

// Add stores an account. Its address is matched without regard to case.
func (m *MemoryDirectory) Add(u keycloakadmin.User) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byEmail[strings.ToLower(u.Email)] = u
}

// FindByEmail implements Directory.
func (m *MemoryDirectory) FindByEmail(_ context.Context, email string) (keycloakadmin.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.byEmail[strings.ToLower(email)]
	if !ok {
		return keycloakadmin.User{}, apperr.New(apperr.KindNotFound, "idp_user_not_found", "account not found")
	}
	return u, nil
}

// Email implements Directory.
func (m *MemoryDirectory) Email(_ context.Context, subject string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.byEmail {
		if u.Subject == subject {
			return u.Email, nil
		}
	}
	return "", apperr.New(apperr.KindNotFound, "idp_user_not_found", "account not found")
}
