package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	apipg "github.com/zikriyonium/TGS/internal/api/pgstore"
	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
)

var bg = context.Background()

var base = time.Date(2030, 9, 1, 10, 0, 0, 0, time.UTC)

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
		ID: id, Code: stations.StationCode("TANZILFA" + suffix), Name: "FA" + suffix,
		Village: "V", District: "Ballia", State: "Uttar Pradesh", CreatedAt: base.Add(-24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("creating a station: %v", err)
	}
	return id
}

func TestGrantListRevokeAgainstPostgres(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	s1, s2 := "sub-"+randHex(t, 6), "sub-"+randHex(t, 6)

	a1, created, err := e.store.Grant(bg, st, s1, "admin-1", base)
	if err != nil || !created || a1.ID == "" || a1.Subject != s1 || a1.Station != st || !a1.GrantedAt.Equal(base) {
		t.Fatalf("Grant() = %+v, %v, %v", a1, created, err)
	}
	again, created, err := e.store.Grant(bg, st, s1, "admin-2", base.Add(time.Hour))
	if err != nil || created || again.ID != a1.ID || !again.GrantedAt.Equal(base) {
		t.Fatalf("granting again must return the existing access: %+v, %v, %v", again, created, err)
	}
	a2, _, err := e.store.Grant(bg, st, s2, "admin-1", base.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	var role, createdBy string
	if err := e.pool.QueryRow(bg, `SELECT role, created_by FROM role_assignments WHERE id = $1::text::bigint`, a1.ID).Scan(&role, &createdBy); err != nil || role != "farmer" || createdBy != "admin-1" {
		t.Fatalf("stored assignment = %s by %s (%v)", role, createdBy, err)
	}

	list, err := e.store.List(bg, st, "", 10)
	if err != nil || len(list) != 2 || list[0].ID != a1.ID || list[1].ID != a2.ID {
		t.Fatalf("List() = %+v, %v", list, err)
	}
	if page, err := e.store.List(bg, st, "", 1); err != nil || len(page) != 1 || page[0].ID != a1.ID {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	if page, err := e.store.List(bg, st, a1.ID, 10); err != nil || len(page) != 1 || page[0].ID != a2.ID {
		t.Fatalf("page after the first = %+v, %v", page, err)
	}
	if other, err := e.store.List(bg, e.station(t), "", 10); err != nil || len(other) != 0 {
		t.Fatalf("another station has no farmers: %+v, %v", other, err)
	}

	if err := e.store.Revoke(bg, e.station(t), a1.ID, "admin-1", base.Add(2*time.Hour)); apperr.CodeOf(err) != "farmer_access_not_found" {
		t.Fatalf("revoking through another station: %v", err)
	}
	if err := e.store.Revoke(bg, st, a1.ID, "admin-3", base.Add(2*time.Hour)); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if err := e.store.Revoke(bg, st, a1.ID, "admin-4", base.Add(3*time.Hour)); err != nil {
		t.Fatalf("revoking twice must not fail: %v", err)
	}
	var revokedBy string
	if err := e.pool.QueryRow(bg, `SELECT revoked_by FROM role_assignments WHERE id = $1::text::bigint`, a1.ID).Scan(&revokedBy); err != nil || revokedBy != "admin-3" {
		t.Fatalf("revoked_by = %q (%v); the first revocation must be kept", revokedBy, err)
	}
	for _, id := range []string{"999999999", "abc", "0", "-1", ""} {
		if err := e.store.Revoke(bg, st, id, "admin-1", base); apperr.CodeOf(err) != "farmer_access_not_found" {
			t.Errorf("Revoke(%q) = %v, want farmer_access_not_found", id, err)
		}
	}

	if list, _ := e.store.List(bg, st, "", 10); len(list) != 1 || list[0].ID != a2.ID {
		t.Fatalf("a revoked farmer must leave the list: %+v", list)
	}
	regranted, created, err := e.store.Grant(bg, st, s1, "admin-1", base.Add(4*time.Hour))
	if err != nil || !created || regranted.ID == a1.ID {
		t.Fatalf("after a revoke the farmer can be given access again as a new assignment: %+v, %v, %v", regranted, created, err)
	}
}

func TestGrantedAccessIsSeenByTheRoleResolver(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	subject := "sub-" + randHex(t, 6)
	resolver, err := apipg.NewResolver(e.pool)
	if err != nil {
		t.Fatal(err)
	}

	a, _, err := e.store.Grant(bg, st, subject, "admin-1", base)
	if err != nil {
		t.Fatal(err)
	}
	p, err := resolver.Resolve(bg, identity.Claims{Subject: subject})
	if err != nil || !p.Can(authz.PermTelemetryRead, authz.Station(st.String())) {
		t.Fatalf("the farmer must be able to read the station: %+v, %v", p, err)
	}
	if p.Can(authz.PermTelemetryRead, authz.Station(e.station(t).String())) {
		t.Fatal("the access must not reach other stations")
	}
	if p.Can(authz.PermAlertAck, authz.Station(st.String())) {
		t.Fatal("a farmer must not acknowledge alerts")
	}

	if err := e.store.Revoke(bg, st, a.ID, "admin-1", base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	p, err = resolver.Resolve(bg, identity.Claims{Subject: subject})
	if err != nil || p.Can(authz.PermTelemetryRead, authz.Station(st.String())) {
		t.Fatalf("after a revoke the farmer must lose access: %+v, %v", p, err)
	}
}

func TestGrantForAnUnknownStation(t *testing.T) {
	e := newEnv(t)
	unknown, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.store.Grant(bg, unknown, "sub-x", "admin-1", base); apperr.CodeOf(err) != "station_not_found" || apperr.KindOf(err) != apperr.KindNotFound {
		t.Fatalf("Grant() for an unknown station: %v", err)
	}
}

func TestListValidation(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	for _, limit := range []int{0, 201} {
		if _, err := e.store.List(bg, st, "", limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
	for _, cursor := range []string{"abc", "-3"} {
		if _, err := e.store.List(bg, st, cursor, 10); apperr.CodeOf(err) != "cursor_invalid" {
			t.Errorf("cursor %q: %v", cursor, err)
		}
	}
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
}
