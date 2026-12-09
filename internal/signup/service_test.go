package signup

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

var bg = context.Background()

var testNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

const goodPassword = "a-very-long-password"

func testStation(t *testing.T) stations.StationID {
	t.Helper()
	id, err := stations.ParseStationID("018f0000-0000-7000-8000-00000000000a")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type fixture struct {
	svc   *Service
	store *MemoryStore
	idp   *MemoryIdentity
	clk   *clock.Fake
	st    stations.StationID
}

func newFixture(t *testing.T, store Store, idp IdentityAdmin) *fixture {
	t.Helper()
	st := testStation(t)
	mem := NewMemoryStore(st)
	mid := NewMemoryIdentity()
	f := &fixture{store: mem, idp: mid, clk: clock.NewFake(testNow), st: st}
	if store == nil {
		store = mem
	}
	if idp == nil {
		idp = mid
	}
	svc, err := NewService(Deps{Store: store, Identity: idp, Clock: f.clk})
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	f.svc = svc
	return f
}

func (f *fixture) invite(t *testing.T) string {
	t.Helper()
	code, _, err := f.svc.CreateInvite(bg, "admin-1", f.st, 0)
	if err != nil {
		t.Fatalf("CreateInvite() error = %v", err)
	}
	return code
}

func TestFullWorkflowApprove(t *testing.T) {
	f := newFixture(t, nil, nil)
	code, inv, err := f.svc.CreateInvite(bg, "admin-1", f.st, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !inv.ExpiresAt.Equal(testNow.Add(DefaultInviteTTL)) || inv.Station != f.st || inv.CreatedBy != "admin-1" {
		t.Fatalf("invite = %+v", inv)
	}

	req, err := f.svc.Redeem(bg, code, "New.Admin@Example.org", goodPassword)
	if err != nil || req.Status != StatusPending || req.Station != f.st {
		t.Fatalf("Redeem() = %+v, %v", req, err)
	}
	subject, ok := f.idp.FindByEmail("new.admin@example.org")
	if !ok || subject != req.Subject {
		t.Fatalf("the account must exist under the lower-case address: %q, %v", subject, ok)
	}
	if f.idp.Enabled(subject) {
		t.Fatal("a pending account must be disabled")
	}

	pending, err := f.svc.ListPending(bg)
	if err != nil || len(pending) != 1 || pending[0].Email != "new.admin@example.org" || pending[0].Request.ID != req.ID {
		t.Fatalf("ListPending() = %+v, %v", pending, err)
	}

	approved, err := f.svc.Approve(bg, req.ID, "admin-2")
	if err != nil || approved.Status != StatusApproved || approved.DecidedBy != "admin-2" {
		t.Fatalf("Approve() = %+v, %v", approved, err)
	}
	if !f.idp.Enabled(subject) {
		t.Fatal("an approved account must be enabled")
	}
	if admins := f.store.StationAdmins(f.st); len(admins) != 1 || admins[0] != subject {
		t.Fatalf("station admins = %v, want the approved user", admins)
	}
	if pending, _ := f.svc.ListPending(bg); len(pending) != 0 {
		t.Fatalf("a decided request is no longer pending: %+v", pending)
	}

	if again, err := f.svc.Approve(bg, req.ID, "admin-2"); err != nil || again.Status != StatusApproved {
		t.Fatalf("approving twice must be harmless: %+v, %v", again, err)
	}
	if admins := f.store.StationAdmins(f.st); len(admins) != 1 {
		t.Fatalf("the role must be granted once, got %v", admins)
	}
	if _, err := f.svc.Reject(bg, req.ID, "admin-2"); apperr.CodeOf(err) != "request_already_approved" {
		t.Fatalf("rejecting an approved request: %v", err)
	}
}

func TestFullWorkflowReject(t *testing.T) {
	f := newFixture(t, nil, nil)
	req, err := f.svc.Redeem(bg, f.invite(t), "someone@example.org", goodPassword)
	if err != nil {
		t.Fatal(err)
	}

	rejected, err := f.svc.Reject(bg, req.ID, "admin-1")
	if err != nil || rejected.Status != StatusRejected {
		t.Fatalf("Reject() = %+v, %v", rejected, err)
	}
	if f.idp.Len() != 0 {
		t.Fatal("a rejected account must be deleted")
	}
	if len(f.store.StationAdmins(f.st)) != 0 {
		t.Fatal("a rejected user must not get the role")
	}
	if again, err := f.svc.Reject(bg, req.ID, "admin-1"); err != nil || again.Status != StatusRejected {
		t.Fatalf("rejecting twice must be harmless: %+v, %v", again, err)
	}
	if _, err := f.svc.Approve(bg, req.ID, "admin-1"); apperr.CodeOf(err) != "request_already_rejected" {
		t.Fatalf("approving a rejected request: %v", err)
	}
	if _, err := f.svc.Approve(bg, "00000000-0000-4000-8000-0000000000ff", "admin-1"); apperr.CodeOf(err) != "signup_request_not_found" {
		t.Fatalf("approving an unknown request: %v", err)
	}
}

func TestRedeemRefusesUnusableInvitesWithOneError(t *testing.T) {
	f := newFixture(t, nil, nil)
	code := f.invite(t)
	if _, err := f.svc.Redeem(bg, code, "first@example.org", goodPassword); err != nil {
		t.Fatal(err)
	}

	unknown, err := NewInviteCode(nil)
	if err != nil {
		t.Fatal(err)
	}
	expired := f.invite(t)
	f.clk.Advance(DefaultInviteTTL + time.Second)

	for name, c := range map[string]string{"malformed": "nope", "unknown": unknown, "already used": code, "expired": expired} {
		_, err := f.svc.Redeem(bg, c, "other@example.org", goodPassword)
		if apperr.CodeOf(err) != "invite_invalid" || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid/invite_invalid", name, err)
		}
	}
	if f.idp.Len() != 1 {
		t.Fatalf("a refused invite must not create an account, accounts = %d", f.idp.Len())
	}
}

func TestRedeemValidatesInputBeforeUsingTheInvite(t *testing.T) {
	f := newFixture(t, nil, nil)
	code := f.invite(t)

	if _, err := f.svc.Redeem(bg, code, "not-an-email", goodPassword); apperr.CodeOf(err) != "email_invalid" {
		t.Errorf("bad e-mail: %v", err)
	}
	if _, err := f.svc.Redeem(bg, code, "ok@example.org", "short"); apperr.CodeOf(err) != "password_invalid" {
		t.Errorf("weak password: %v", err)
	}
	if _, err := f.svc.Redeem(bg, code, "ok@example.org", goodPassword); err != nil {
		t.Fatalf("a mistake in the form must not burn the invite: %v", err)
	}
}

func TestRedeemTakenEmailReleasesTheInvite(t *testing.T) {
	f := newFixture(t, nil, nil)
	if _, err := f.svc.Redeem(bg, f.invite(t), "taken@example.org", goodPassword); err != nil {
		t.Fatal(err)
	}

	second := f.invite(t)
	_, err := f.svc.Redeem(bg, second, "taken@example.org", goodPassword)
	if apperr.CodeOf(err) != "email_unavailable" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("err = %v, want conflict/email_unavailable", err)
	}
	if _, err := f.svc.Redeem(bg, second, "free@example.org", goodPassword); err != nil {
		t.Fatalf("the invite must be usable again after a taken e-mail address: %v", err)
	}
}

type flakyIdentity struct {
	*MemoryIdentity
	mu         sync.Mutex
	failCreate error
	failEnable error
}

func (f *flakyIdentity) CreateUser(ctx context.Context, email, password string) (string, error) {
	f.mu.Lock()
	err := f.failCreate
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	return f.MemoryIdentity.CreateUser(ctx, email, password)
}

func (f *flakyIdentity) SetEnabled(ctx context.Context, subject string, enabled bool) error {
	f.mu.Lock()
	err := f.failEnable
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.MemoryIdentity.SetEnabled(ctx, subject, enabled)
}

func (f *flakyIdentity) set(create, enable error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failCreate, f.failEnable = create, enable
}

func TestRedeemWhenTheIdentityProviderIsDown(t *testing.T) {
	idp := &flakyIdentity{MemoryIdentity: NewMemoryIdentity()}
	f := newFixture(t, nil, idp)
	code := f.invite(t)

	idp.set(apperr.New(apperr.KindUnavailable, "idp_unavailable", "the identity provider is unreachable"), nil)
	if _, err := f.svc.Redeem(bg, code, "a@example.org", goodPassword); apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("err = %v, want unavailable", err)
	}
	if pending, _ := f.svc.ListPending(bg); len(pending) != 0 {
		t.Fatalf("no request must exist after a failed sign-up: %+v", pending)
	}

	idp.set(apperr.New(apperr.KindInvalid, "idp_rejected", "rejected"), nil)
	if _, err := f.svc.Redeem(bg, code, "a@example.org", goodPassword); apperr.CodeOf(err) != "signup_rejected" {
		t.Fatalf("err = %v, want signup_rejected", err)
	}

	idp.set(nil, nil)
	if _, err := f.svc.Redeem(bg, code, "a@example.org", goodPassword); err != nil {
		t.Fatalf("after recovery the same code must work: %v", err)
	}
}

type failingRequests struct {
	*MemoryStore
	fail bool
}

func (f *failingRequests) CreateRequest(ctx context.Context, n NewRequest) (Request, error) {
	if f.fail {
		return Request{}, apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")
	}
	return f.MemoryStore.CreateRequest(ctx, n)
}

func TestRedeemUndoesTheAccountWhenTheRequestCannotBeStored(t *testing.T) {
	st := testStation(t)
	store := &failingRequests{MemoryStore: NewMemoryStore(st), fail: true}
	idp := NewMemoryIdentity()
	svc, err := NewService(Deps{Store: store, Identity: idp, Clock: clock.NewFake(testNow)})
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := svc.CreateInvite(bg, "admin-1", st, 0)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.Redeem(bg, code, "a@example.org", goodPassword); apperr.CodeOf(err) != "db_down" {
		t.Fatalf("err = %v, want db_down", err)
	}
	if idp.Len() != 0 {
		t.Fatal("the account must be deleted when the request could not be stored")
	}

	store.fail = false
	if _, err := svc.Redeem(bg, code, "a@example.org", goodPassword); err != nil {
		t.Fatalf("the invite must be usable again: %v", err)
	}
}

func TestApproveRetriesOnlyTheEnabling(t *testing.T) {
	idp := &flakyIdentity{MemoryIdentity: NewMemoryIdentity()}
	f := newFixture(t, nil, idp)
	req, err := f.svc.Redeem(bg, f.invite(t), "a@example.org", goodPassword)
	if err != nil {
		t.Fatal(err)
	}

	idp.set(nil, apperr.New(apperr.KindUnavailable, "idp_unavailable", "the identity provider is unreachable"))
	if _, err := f.svc.Approve(bg, req.ID, "admin-1"); apperr.CodeOf(err) != "identity_provider_unavailable" {
		t.Fatalf("err = %v, want identity_provider_unavailable", err)
	}
	if admins := f.store.StationAdmins(f.st); len(admins) != 1 {
		t.Fatalf("the role is granted even though enabling failed: %v", admins)
	}
	if idp.Enabled(req.Subject) {
		t.Fatal("the account must still be disabled")
	}

	idp.set(nil, nil)
	if _, err := f.svc.Approve(bg, req.ID, "admin-1"); err != nil {
		t.Fatalf("the second approval must succeed: %v", err)
	}
	if !idp.Enabled(req.Subject) || len(f.store.StationAdmins(f.st)) != 1 {
		t.Fatal("the account must be enabled and the role granted exactly once")
	}

	idp.set(nil, apperr.New(apperr.KindNotFound, "idp_user_not_found", "gone"))
	if _, err := f.svc.Approve(bg, req.ID, "admin-1"); apperr.CodeOf(err) != "signup_account_missing" {
		t.Fatalf("an account that vanished: %v", err)
	}
}

func TestOnlyOneOfSeveralConcurrentRedemptionsWins(t *testing.T) {
	f := newFixture(t, nil, nil)
	code := f.invite(t)

	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			email := "user" + string(rune('a'+i)) + "@example.org"
			if _, err := f.svc.Redeem(bg, code, email, goodPassword); err == nil {
				mu.Lock()
				successes++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if successes != 1 || f.idp.Len() != 1 {
		t.Fatalf("successes = %d, accounts = %d; a one-time invite must work exactly once", successes, f.idp.Len())
	}
}

func TestListPendingToleratesAnUnreadableEmail(t *testing.T) {
	f := newFixture(t, nil, nil)
	req, err := f.svc.Redeem(bg, f.invite(t), "a@example.org", goodPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.idp.DeleteUser(bg, req.Subject); err != nil {
		t.Fatal(err)
	}

	pending, err := f.svc.ListPending(bg)
	if err != nil || len(pending) != 1 || pending[0].Email != "" {
		t.Fatalf("ListPending() = %+v, %v; an unreadable e-mail must be left empty, not fail the list", pending, err)
	}
}

func TestCreateInviteValidation(t *testing.T) {
	f := newFixture(t, nil, nil)
	other, err := stations.ParseStationID("018f0000-0000-7000-8000-0000000000bb")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		by      string
		station stations.StationID
		ttl     time.Duration
		code    string
	}{
		{"no creator", "", f.st, 0, "invite_invalid_creator"},
		{"no station", "admin-1", stations.StationID{}, 0, "station_id_invalid"},
		{"ttl below an hour", "admin-1", f.st, time.Minute, "invite_ttl_invalid"},
		{"ttl above 14 days", "admin-1", f.st, 15 * 24 * time.Hour, "invite_ttl_invalid"},
		{"negative ttl", "admin-1", f.st, -time.Hour, "invite_ttl_invalid"},
		{"unknown station", "admin-1", other, 0, "station_not_found"},
	}
	for _, tt := range tests {
		if _, _, err := f.svc.CreateInvite(bg, tt.by, tt.station, tt.ttl); apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: err = %v, want %s", tt.name, err, tt.code)
		}
	}
	if _, inv, err := f.svc.CreateInvite(bg, "admin-1", f.st, time.Hour); err != nil || !inv.ExpiresAt.Equal(testNow.Add(time.Hour)) {
		t.Errorf("a one-hour invite: %+v, %v", inv, err)
	}
}

func TestNewServiceValidation(t *testing.T) {
	if _, err := NewService(Deps{Identity: NewMemoryIdentity()}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no store: %v", err)
	}
	if _, err := NewService(Deps{Store: NewMemoryStore()}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no identity provider: %v", err)
	}
}
