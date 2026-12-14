package access

import (
	"context"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/identity/keycloakadmin"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

var bg = context.Background()

var testNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

type fixture struct {
	svc     *Service
	store   *MemoryStore
	dir     *MemoryDirectory
	station stations.StationID
}

func newFixture(t *testing.T, mutate func(*Config)) *fixture {
	t.Helper()
	st, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{store: NewMemoryStore(st), dir: NewMemoryDirectory(), station: st}
	f.dir.Add(keycloakadmin.User{Subject: "sub-1", Email: "farmer@example.org", Enabled: true, EmailVerified: true})
	f.dir.Add(keycloakadmin.User{Subject: "sub-2", Email: "second@example.org", Enabled: true, EmailVerified: true})
	f.dir.Add(keycloakadmin.User{Subject: "sub-off", Email: "disabled@example.org", Enabled: false, EmailVerified: true})
	f.dir.Add(keycloakadmin.User{Subject: "sub-new", Email: "unverified@example.org", Enabled: true, EmailVerified: false})

	cfg := Config{Store: f.store, Directory: f.dir, Clock: clock.NewFake(testNow)}
	if mutate != nil {
		mutate(&cfg)
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	f.svc = svc
	return f
}

func TestGrantAndListAndRevoke(t *testing.T) {
	f := newFixture(t, nil)

	g, err := f.svc.GrantFarmer(bg, "admin-1", f.station, "Farmer@Example.org")
	if err != nil || !g.Created || g.Email != "farmer@example.org" || g.Access.Subject != "sub-1" || g.Access.Station != f.station || !g.Access.GrantedAt.Equal(testNow) {
		t.Fatalf("GrantFarmer() = %+v, %v", g, err)
	}

	again, err := f.svc.GrantFarmer(bg, "admin-2", f.station, "farmer@example.org")
	if err != nil || again.Created || again.Access.ID != g.Access.ID {
		t.Fatalf("granting again must return the existing access: %+v, %v", again, err)
	}
	if _, err := f.svc.GrantFarmer(bg, "admin-1", f.station, "second@example.org"); err != nil {
		t.Fatal(err)
	}

	list, err := f.svc.ListFarmers(bg, f.station, "", 10)
	if err != nil || len(list) != 2 || list[0].Email != "farmer@example.org" || list[1].Email != "second@example.org" || list[0].Access.ID != g.Access.ID {
		t.Fatalf("ListFarmers() = %+v, %v", list, err)
	}
	next, err := f.svc.ListFarmers(bg, f.station, list[0].Access.ID, 10)
	if err != nil || len(next) != 1 || next[0].Email != "second@example.org" {
		t.Fatalf("the page after the first = %+v, %v", next, err)
	}

	if err := f.svc.RevokeFarmer(bg, "admin-1", f.station, g.Access.ID); err != nil {
		t.Fatalf("RevokeFarmer() error = %v", err)
	}
	if err := f.svc.RevokeFarmer(bg, "admin-1", f.station, g.Access.ID); err != nil {
		t.Fatalf("revoking twice must not fail: %v", err)
	}
	if list, _ := f.svc.ListFarmers(bg, f.station, "", 10); len(list) != 1 || list[0].Email != "second@example.org" {
		t.Fatalf("a revoked farmer must leave the list: %+v", list)
	}

	regranted, err := f.svc.GrantFarmer(bg, "admin-1", f.station, "farmer@example.org")
	if err != nil || !regranted.Created || regranted.Access.ID == g.Access.ID {
		t.Fatalf("after a revoke the farmer can be given access again, as a new assignment: %+v, %v", regranted, err)
	}
}

func TestGrantRefusals(t *testing.T) {
	f := newFixture(t, nil)

	tests := []struct {
		name  string
		actor string
		email string
		code  string
		kind  apperr.Kind
	}{
		{"unknown address", "admin-1", "nobody@example.org", "farmer_not_found", apperr.KindNotFound},
		{"disabled account looks like a missing one", "admin-1", "disabled@example.org", "farmer_not_found", apperr.KindNotFound},
		{"unverified address", "admin-1", "unverified@example.org", "farmer_email_not_verified", apperr.KindConflict},
		{"not an address", "admin-1", "not-an-email", "email_invalid", apperr.KindInvalid},
		{"empty address", "admin-1", "", "email_invalid", apperr.KindInvalid},
		{"nobody who grants", "", "farmer@example.org", "actor_invalid", apperr.KindInvalid},
	}
	for _, tt := range tests {
		_, err := f.svc.GrantFarmer(bg, tt.actor, f.station, tt.email)
		if apperr.CodeOf(err) != tt.code || apperr.KindOf(err) != tt.kind {
			t.Errorf("%s: err = %v (code %q), want %s/%s", tt.name, err, apperr.CodeOf(err), tt.kind, tt.code)
		}
	}
	if _, err := f.svc.GrantFarmer(bg, "admin-1", stations.StationID{}, "farmer@example.org"); apperr.CodeOf(err) != "station_id_invalid" {
		t.Errorf("no station: %v", err)
	}

	other, _ := stations.NewStationID(nil, nil)
	if _, err := f.svc.GrantFarmer(bg, "admin-1", other, "farmer@example.org"); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("an unknown station: %v", err)
	}
	if list, _ := f.svc.ListFarmers(bg, f.station, "", 10); len(list) != 0 {
		t.Fatalf("a refused grant must leave nothing behind: %+v", list)
	}
}

func TestUnverifiedAddressesCanBeAllowedForDevelopment(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.AllowUnverifiedEmail = true })
	if g, err := f.svc.GrantFarmer(bg, "admin-1", f.station, "unverified@example.org"); err != nil || !g.Created {
		t.Fatalf("GrantFarmer() = %+v, %v", g, err)
	}
	if _, err := f.svc.GrantFarmer(bg, "admin-1", f.station, "disabled@example.org"); apperr.CodeOf(err) != "farmer_not_found" {
		t.Fatalf("a disabled account is never accepted: %v", err)
	}
}

func TestRevokeOnlyWorksInTheRightStation(t *testing.T) {
	f := newFixture(t, nil)
	g, err := f.svc.GrantFarmer(bg, "admin-1", f.station, "farmer@example.org")
	if err != nil {
		t.Fatal(err)
	}

	other, _ := stations.NewStationID(nil, nil)
	if err := f.svc.RevokeFarmer(bg, "admin-1", other, g.Access.ID); apperr.CodeOf(err) != "farmer_access_not_found" {
		t.Fatalf("an access of another station: %v", err)
	}
	if err := f.svc.RevokeFarmer(bg, "admin-1", f.station, "999"); apperr.CodeOf(err) != "farmer_access_not_found" {
		t.Fatalf("an unknown access: %v", err)
	}
	if err := f.svc.RevokeFarmer(bg, "", f.station, g.Access.ID); apperr.CodeOf(err) != "actor_invalid" {
		t.Fatalf("nobody who revokes: %v", err)
	}
	if list, _ := f.svc.ListFarmers(bg, f.station, "", 10); len(list) != 1 {
		t.Fatalf("the farmer must still have access: %+v", list)
	}
}

func TestListToleratesAnUnreadableAddress(t *testing.T) {
	f := newFixture(t, nil)
	if _, err := f.store.Grant(bg, f.station, "sub-gone", "admin-1", testNow); err != nil {
		t.Fatal(err)
	}

	list, err := f.svc.ListFarmers(bg, f.station, "", 10)
	if err != nil || len(list) != 1 || list[0].Email != "" {
		t.Fatalf("ListFarmers() = %+v, %v; an address that cannot be read must be left empty", list, err)
	}
}

func TestListValidation(t *testing.T) {
	f := newFixture(t, nil)
	for _, limit := range []int{0, -1, MaxListLimit + 1} {
		if _, err := f.svc.ListFarmers(bg, f.station, "", limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
	for _, cursor := range []string{"abc", "-5"} {
		if _, err := f.svc.ListFarmers(bg, f.station, cursor, 10); apperr.CodeOf(err) != "cursor_invalid" {
			t.Errorf("cursor %q: %v", cursor, err)
		}
	}
}

func TestMemoryStoreHonoursCancellation(t *testing.T) {
	f := newFixture(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := f.store.Grant(ctx, f.station, "s", "a", testNow); err == nil {
		t.Error("Grant() must stop on a cancelled context")
	}
	if _, err := f.store.List(ctx, f.station, "", 10); err == nil {
		t.Error("List() must stop on a cancelled context")
	}
}

func TestNewServiceValidation(t *testing.T) {
	if _, err := NewService(Config{Directory: NewMemoryDirectory()}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no store: %v", err)
	}
	if _, err := NewService(Config{Store: NewMemoryStore()}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no directory: %v", err)
	}
}
