package signup

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
)

type memInvite struct {
	Invite
	hash []byte
}

// MemoryStore is an in-memory Store for tests and local development.
type MemoryStore struct {
	mu       sync.Mutex
	known    map[stations.StationID]bool
	next     int
	invites  []*memInvite
	requests []*Request
	admins   map[stations.StationID][]string
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore creates an empty store. If known stations are given, invites
// for other stations are refused (as the database does with its foreign key).
func NewMemoryStore(known ...stations.StationID) *MemoryStore {
	m := &MemoryStore{known: make(map[stations.StationID]bool), admins: make(map[stations.StationID][]string)}
	for _, id := range known {
		m.known[id] = true
	}
	return m
}

func (m *MemoryStore) newID() string {
	m.next++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", m.next)
}

// StationAdmins returns the subjects that were granted the station_admin role
// of a station by approving a request.
func (m *MemoryStore) StationAdmins(station stations.StationID) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.admins[station])
}

// CreateInvite implements Store.
func (m *MemoryStore) CreateInvite(_ context.Context, n NewInvite) (Invite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.known) > 0 && !m.known[n.Station] {
		return Invite{}, apperr.New(apperr.KindNotFound, "station_not_found", "station not found")
	}
	for _, existing := range m.invites {
		if bytes.Equal(existing.hash, n.CodeHash) {
			return Invite{}, apperr.New(apperr.KindConflict, "invite_exists", "an invite with this code already exists")
		}
	}
	inv := &memInvite{
		Invite: Invite{ID: m.newID(), Station: n.Station, CreatedBy: n.CreatedBy, CreatedAt: n.CreatedAt, ExpiresAt: n.ExpiresAt},
		hash:   bytes.Clone(n.CodeHash),
	}
	m.invites = append(m.invites, inv)
	return inv.Invite, nil
}

// ClaimInvite implements Store.
func (m *MemoryStore) ClaimInvite(_ context.Context, codeHash []byte, now time.Time) (Invite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, inv := range m.invites {
		if !bytes.Equal(inv.hash, codeHash) {
			continue
		}
		if !inv.RedeemedAt.IsZero() || !inv.RevokedAt.IsZero() || !now.Before(inv.ExpiresAt) {
			return Invite{}, InviteInvalid()
		}
		inv.RedeemedAt = now
		return inv.Invite, nil
	}
	return Invite{}, InviteInvalid()
}

// ReleaseInvite implements Store.
func (m *MemoryStore) ReleaseInvite(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, r := range m.requests {
		if r.InviteID == id {
			return nil
		}
	}
	for _, inv := range m.invites {
		if inv.ID == id {
			inv.RedeemedAt = time.Time{}
		}
	}
	return nil
}

// CreateRequest implements Store.
func (m *MemoryStore) CreateRequest(_ context.Context, n NewRequest) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, r := range m.requests {
		if r.Subject == n.Subject || r.InviteID == n.InviteID {
			return Request{}, apperr.New(apperr.KindConflict, "request_exists", "a sign-up request already exists for this invite or user")
		}
	}
	r := &Request{ID: m.newID(), InviteID: n.InviteID, Subject: n.Subject, Station: n.Station, Status: StatusPending, CreatedAt: n.CreatedAt}
	m.requests = append(m.requests, r)
	return *r, nil
}

// ListPending implements Store.
func (m *MemoryStore) ListPending(_ context.Context, limit int) ([]Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Request
	for _, r := range m.requests {
		if r.Status == StatusPending {
			out = append(out, *r)
		}
	}
	slices.SortFunc(out, func(a, b Request) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) find(id string) *Request {
	for _, r := range m.requests {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// Approve implements Store.
func (m *MemoryStore) Approve(_ context.Context, id, by string, now time.Time) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	r := m.find(id)
	if r == nil {
		return Request{}, RequestNotFound()
	}
	switch r.Status {
	case StatusApproved:
		return *r, nil
	case StatusRejected:
		return Request{}, apperr.New(apperr.KindConflict, "request_already_rejected", "this sign-up request was already rejected")
	}
	r.Status, r.DecidedAt, r.DecidedBy = StatusApproved, now, by
	if !slices.Contains(m.admins[r.Station], r.Subject) {
		m.admins[r.Station] = append(m.admins[r.Station], r.Subject)
	}
	return *r, nil
}

// Reject implements Store.
func (m *MemoryStore) Reject(_ context.Context, id, by string, now time.Time) (Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	r := m.find(id)
	if r == nil {
		return Request{}, RequestNotFound()
	}
	switch r.Status {
	case StatusRejected:
		return *r, nil
	case StatusApproved:
		return Request{}, apperr.New(apperr.KindConflict, "request_already_approved", "this sign-up request was already approved")
	}
	r.Status, r.DecidedAt, r.DecidedBy = StatusRejected, now, by
	return *r, nil
}

type memUser struct {
	email   string
	enabled bool
}

// MemoryIdentity is an in-memory IdentityAdmin for tests and local
// development.
type MemoryIdentity struct {
	mu      sync.Mutex
	next    int
	byEmail map[string]string
	users   map[string]*memUser
}

var _ IdentityAdmin = (*MemoryIdentity)(nil)

// NewMemoryIdentity creates an identity provider without accounts.
func NewMemoryIdentity() *MemoryIdentity {
	return &MemoryIdentity{byEmail: make(map[string]string), users: make(map[string]*memUser)}
}

// CreateUser implements IdentityAdmin.
func (m *MemoryIdentity) CreateUser(_ context.Context, email, password string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if email == "" || password == "" {
		return "", apperr.New(apperr.KindInvalid, "idp_rejected", "the identity provider rejected the request")
	}
	if _, taken := m.byEmail[email]; taken {
		return "", apperr.New(apperr.KindConflict, "idp_user_exists", "an account with this e-mail address already exists")
	}
	m.next++
	id := fmt.Sprintf("11111111-0000-4000-8000-%012d", m.next)
	m.byEmail[email] = id
	m.users[id] = &memUser{email: email}
	return id, nil
}

// SetEnabled implements IdentityAdmin.
func (m *MemoryIdentity) SetEnabled(_ context.Context, subject string, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[subject]
	if !ok {
		return apperr.New(apperr.KindNotFound, "idp_user_not_found", "account not found")
	}
	u.enabled = enabled
	return nil
}

// DeleteUser implements IdentityAdmin.
func (m *MemoryIdentity) DeleteUser(_ context.Context, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u, ok := m.users[subject]; ok {
		delete(m.byEmail, u.email)
		delete(m.users, subject)
	}
	return nil
}

// Email implements IdentityAdmin.
func (m *MemoryIdentity) Email(_ context.Context, subject string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[subject]
	if !ok {
		return "", apperr.New(apperr.KindNotFound, "idp_user_not_found", "account not found")
	}
	return u.email, nil
}

// FindByEmail returns the subject of the account with the given e-mail address.
func (m *MemoryIdentity) FindByEmail(email string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byEmail[email]
	return id, ok
}

// Enabled reports whether the account exists and is enabled.
func (m *MemoryIdentity) Enabled(subject string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[subject]
	return ok && u.enabled
}

// Len returns the number of accounts.
func (m *MemoryIdentity) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.users)
}
