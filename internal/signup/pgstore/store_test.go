package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/signup"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
)

var bg = context.Background()

var base = time.Date(2030, 4, 1, 10, 0, 0, 0, time.UTC)

type env struct {
	pool  *pgxpool.Pool
	store *Store
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func newEnv(t *testing.T) *env {
	t.Helper()
	url := os.Getenv("TGS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TGS_TEST_DATABASE_URL is not set; skipping database tests")
	}
	pool, err := postgres.Connect(bg, postgres.Options{URL: url})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(pool.Close)
	store, err := New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &env{pool: pool, store: store}
}

func (e *env) station(t *testing.T) stations.StationID {
	t.Helper()
	repo, err := stationspg.New(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	id, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	suffix := randHex(t, 4)
	err = repo.Create(bg, stations.Station{
		ID: id, Code: stations.StationCode("TANZILSU" + suffix), Name: "SU" + suffix,
		Village: "V", District: "Ballia", State: "Uttar Pradesh", CreatedAt: base.Add(-24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("creating a station: %v", err)
	}
	return id
}

// invite creates an invite for st and returns its code hash and the invite.
func (e *env) invite(t *testing.T, st stations.StationID, expires time.Time) ([]byte, signup.Invite) {
	t.Helper()
	code, err := signup.NewInviteCode(nil)
	if err != nil {
		t.Fatal(err)
	}
	hash := signup.HashCode(code)
	inv, err := e.store.CreateInvite(bg, signup.NewInvite{CodeHash: hash, Station: st, CreatedBy: "admin-1", CreatedAt: base, ExpiresAt: expires})
	if err != nil {
		t.Fatalf("CreateInvite() error = %v", err)
	}
	return hash, inv
}

func (e *env) adminCount(t *testing.T, subject string, st stations.StationID) int {
	t.Helper()
	var n int
	err := e.pool.QueryRow(bg, `
		SELECT count(*) FROM role_assignments
		WHERE subject = $1 AND role = 'station_admin' AND station_id = $2::text::uuid AND revoked_at IS NULL`,
		subject, st.String()).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInviteLifecycle(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	hash, inv := e.invite(t, st, base.Add(time.Hour))
	if inv.ID == "" || inv.Station != st {
		t.Fatalf("invite = %+v", inv)
	}

	if _, err := e.store.ClaimInvite(bg, signup.HashCode("tgsi_unknown"), base); apperr.CodeOf(err) != "invite_invalid" {
		t.Fatalf("unknown code: %v", err)
	}
	if _, err := e.store.ClaimInvite(bg, hash, base.Add(2*time.Hour)); apperr.CodeOf(err) != "invite_invalid" {
		t.Fatalf("expired invite: %v", err)
	}

	claimed, err := e.store.ClaimInvite(bg, hash, base.Add(time.Minute))
	if err != nil || claimed.ID != inv.ID || claimed.Station != st {
		t.Fatalf("ClaimInvite() = %+v, %v", claimed, err)
	}
	if _, err := e.store.ClaimInvite(bg, hash, base.Add(2*time.Minute)); apperr.CodeOf(err) != "invite_invalid" {
		t.Fatalf("an invite can be claimed only once: %v", err)
	}

	if err := e.store.ReleaseInvite(bg, inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.ClaimInvite(bg, hash, base.Add(3*time.Minute)); err != nil {
		t.Fatalf("a released invite can be claimed again: %v", err)
	}

	unknown, _ := stations.NewStationID(nil, nil)
	_, err = e.store.CreateInvite(bg, signup.NewInvite{CodeHash: signup.HashCode("x"), Station: unknown, CreatedBy: "a", CreatedAt: base, ExpiresAt: base.Add(time.Hour)})
	if apperr.CodeOf(err) != "station_not_found" {
		t.Fatalf("an invite for an unknown station: %v", err)
	}
	_, err = e.store.CreateInvite(bg, signup.NewInvite{CodeHash: hash, Station: st, CreatedBy: "a", CreatedAt: base, ExpiresAt: base.Add(time.Hour)})
	if apperr.CodeOf(err) != "invite_exists" {
		t.Fatalf("the same code twice: %v", err)
	}
}

func TestOnlyOneOfSeveralConcurrentClaimsWins(t *testing.T) {
	e := newEnv(t)
	hash, _ := e.invite(t, e.station(t), base.Add(time.Hour))

	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.store.ClaimInvite(bg, hash, base.Add(time.Minute)); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d claims succeeded, want exactly 1", wins)
	}
}

func TestRequestApproveAndRejectFlow(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	_, inv1 := e.invite(t, st, base.Add(time.Hour))
	_, inv2 := e.invite(t, st, base.Add(time.Hour))
	subject1, subject2 := "kc-"+randHex(t, 6), "kc-"+randHex(t, 6)

	r1, err := e.store.CreateRequest(bg, signup.NewRequest{InviteID: inv1.ID, Subject: subject1, Station: st, CreatedAt: base})
	if err != nil || r1.Status != signup.StatusPending || r1.Station != st || !r1.DecidedAt.IsZero() {
		t.Fatalf("CreateRequest() = %+v, %v", r1, err)
	}
	r2, err := e.store.CreateRequest(bg, signup.NewRequest{InviteID: inv2.ID, Subject: subject2, Station: st, CreatedAt: base.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := e.store.CreateRequest(bg, signup.NewRequest{InviteID: inv1.ID, Subject: "kc-" + randHex(t, 6), Station: st, CreatedAt: base}); apperr.CodeOf(err) != "request_exists" {
		t.Fatalf("a second request for one invite: %v", err)
	}
	if _, err := e.store.CreateRequest(bg, signup.NewRequest{InviteID: inv2.ID, Subject: subject1, Station: st, CreatedAt: base}); apperr.CodeOf(err) != "request_exists" {
		t.Fatalf("a second request for one user: %v", err)
	}

	pending, err := e.store.ListPending(bg, 10000)
	if err != nil {
		t.Fatal(err)
	}
	pos := func(id string) int {
		for i, r := range pending {
			if r.ID == id {
				return i
			}
		}
		return -1
	}
	if pos(r1.ID) < 0 || pos(r2.ID) < 0 || pos(r1.ID) > pos(r2.ID) {
		t.Fatalf("pending requests must be listed oldest first: positions %d and %d", pos(r1.ID), pos(r2.ID))
	}

	decidedAt := base.Add(time.Hour)
	approved, err := e.store.Approve(bg, r1.ID, "admin-2", decidedAt)
	if err != nil || approved.Status != signup.StatusApproved || approved.DecidedBy != "admin-2" || !approved.DecidedAt.Equal(decidedAt) {
		t.Fatalf("Approve() = %+v, %v", approved, err)
	}
	if e.adminCount(t, subject1, st) != 1 {
		t.Fatal("approving must grant the station_admin role")
	}
	if again, err := e.store.Approve(bg, r1.ID, "admin-3", decidedAt.Add(time.Hour)); err != nil || again.DecidedBy != "admin-2" {
		t.Fatalf("approving twice must change nothing: %+v, %v", again, err)
	}
	if e.adminCount(t, subject1, st) != 1 {
		t.Fatal("the role must be granted exactly once")
	}
	if _, err := e.store.Reject(bg, r1.ID, "admin-2", decidedAt); apperr.CodeOf(err) != "request_already_approved" {
		t.Fatalf("rejecting an approved request: %v", err)
	}

	rejected, err := e.store.Reject(bg, r2.ID, "admin-2", decidedAt)
	if err != nil || rejected.Status != signup.StatusRejected {
		t.Fatalf("Reject() = %+v, %v", rejected, err)
	}
	if e.adminCount(t, subject2, st) != 0 {
		t.Fatal("a rejected request must not grant a role")
	}
	if _, err := e.store.Approve(bg, r2.ID, "admin-2", decidedAt); apperr.CodeOf(err) != "request_already_rejected" {
		t.Fatalf("approving a rejected request: %v", err)
	}
	if _, err := e.store.Approve(bg, "00000000-0000-4000-8000-0000000000ff", "admin-2", decidedAt); apperr.CodeOf(err) != "signup_request_not_found" {
		t.Fatalf("an unknown request: %v", err)
	}

	left, err := e.store.ListPending(bg, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range left {
		if r.ID == r1.ID || r.ID == r2.ID {
			t.Fatalf("a decided request must not be pending: %+v", r)
		}
	}
}

func TestReleaseDoesNotUndoAnInviteThatHasARequest(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	hash, inv := e.invite(t, st, base.Add(time.Hour))
	if _, err := e.store.ClaimInvite(bg, hash, base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.CreateRequest(bg, signup.NewRequest{InviteID: inv.ID, Subject: "kc-" + randHex(t, 6), Station: st, CreatedAt: base}); err != nil {
		t.Fatal(err)
	}

	if err := e.store.ReleaseInvite(bg, inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.ClaimInvite(bg, hash, base.Add(2*time.Minute)); apperr.CodeOf(err) != "invite_invalid" {
		t.Fatalf("an invite that has a request must stay used: %v", err)
	}
}

func TestNewRejectsANilPool(t *testing.T) {
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
}
