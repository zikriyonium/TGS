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

	"github.com/zikriyonium/TGS/internal/audit"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

var bg = context.Background()

var base = time.Date(2031, 1, 1, 10, 0, 0, 0, time.UTC)

func newEnv(t *testing.T) (*Store, *pgxpool.Pool) {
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
	return store, pool
}

func uniqueActor(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "actor-" + hex.EncodeToString(b)
}

func TestInsertAndListAgainstPostgres(t *testing.T) {
	store, _ := newEnv(t)
	actor, other := uniqueActor(t), uniqueActor(t)
	station := "018f0000-0000-7000-8000-0000000000a1"

	events := []audit.Event{
		{At: base, Source: "api", Action: "station_created", Actor: actor, Station: station, Details: map[string]string{"code": "TANZILREOTI"}},
		{At: base.Add(time.Minute), Source: "api", Action: "device_bound", Actor: actor, Station: station, Device: "ESP32-S3-SIM-000001", Target: "t-1"},
		{At: base.Add(2 * time.Minute), Source: "worker", Action: "command_answered", Actor: other, Subject: "sub-ü", Details: map[string]string{"status": "acked"}},
	}
	if err := store.Insert(bg, events); err != nil {
		t.Fatalf("Insert() error = %v", err)
	}
	if err := store.Insert(bg, nil); err != nil {
		t.Fatalf("inserting nothing: %v", err)
	}

	mine, err := store.List(bg, audit.Filter{Actor: actor}, 0, 10)
	if err != nil || len(mine) != 2 {
		t.Fatalf("List() = %+v, %v", mine, err)
	}
	newest, oldest := mine[0], mine[1]
	if newest.Action != "device_bound" || newest.Device != "ESP32-S3-SIM-000001" || newest.Target != "t-1" || newest.Station != station ||
		newest.Source != "api" || !newest.At.Equal(base.Add(time.Minute)) || len(newest.Details) != 0 || newest.ID <= oldest.ID {
		t.Fatalf("newest = %+v; events come newest first", newest)
	}
	if oldest.Action != "station_created" || oldest.Details["code"] != "TANZILREOTI" || oldest.Device != "" || oldest.Subject != "" {
		t.Fatalf("oldest = %+v; an empty field must come back empty", oldest)
	}

	answered, err := store.List(bg, audit.Filter{Actor: other}, 0, 10)
	if err != nil || len(answered) != 1 || answered[0].Subject != "sub-ü" || answered[0].Details["status"] != "acked" || answered[0].Source != "worker" {
		t.Fatalf("List() of the other actor = %+v, %v", answered, err)
	}

	byAction, err := store.List(bg, audit.Filter{Actor: actor, Action: "device_bound"}, 0, 10)
	if err != nil || len(byAction) != 1 {
		t.Fatalf("filter by action = %+v, %v", byAction, err)
	}
	byStation, err := store.List(bg, audit.Filter{Actor: actor, Station: station}, 0, 10)
	if err != nil || len(byStation) != 2 {
		t.Fatalf("filter by station = %+v, %v", byStation, err)
	}
	bySubject, err := store.List(bg, audit.Filter{Subject: "sub-ü"}, 0, 10)
	if err != nil || len(bySubject) < 1 {
		t.Fatalf("filter by subject = %+v, %v", bySubject, err)
	}
	byTime, err := store.List(bg, audit.Filter{Actor: actor, From: base.Add(30 * time.Second), To: base.Add(2 * time.Minute)}, 0, 10)
	if err != nil || len(byTime) != 1 || byTime[0].Action != "device_bound" {
		t.Fatalf("filter by time = %+v, %v", byTime, err)
	}

	page, err := store.List(bg, audit.Filter{Actor: actor}, 0, 1)
	if err != nil || len(page) != 1 || page[0].ID != newest.ID {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	next, err := store.List(bg, audit.Filter{Actor: actor}, newest.ID, 10)
	if err != nil || len(next) != 1 || next[0].ID != oldest.ID {
		t.Fatalf("page after the first = %+v, %v", next, err)
	}

	for _, limit := range []int{0, 501} {
		if _, err := store.List(bg, audit.Filter{}, 0, limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestInsertRefusesInvalidEvents(t *testing.T) {
	store, _ := newEnv(t)
	actor := uniqueActor(t)

	good := audit.Event{At: base, Source: "api", Action: "thing_done", Actor: actor}
	bad := audit.Event{At: base, Source: "api", Action: "Bad Action", Actor: actor}
	if err := store.Insert(bg, []audit.Event{good, bad}); apperr.CodeOf(err) != "audit_event_invalid" {
		t.Fatalf("Insert() error = %v", err)
	}
	if got, _ := store.List(bg, audit.Filter{Actor: actor}, 0, 10); len(got) != 0 {
		t.Fatalf("a refused batch must store nothing: %+v", got)
	}
}

func TestTheTableIsAppendOnly(t *testing.T) {
	store, pool := newEnv(t)
	actor := uniqueActor(t)
	if err := store.Insert(bg, []audit.Event{{At: base, Source: "api", Action: "thing_done", Actor: actor}}); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(bg, `UPDATE audit_events SET actor = 'someone-else' WHERE actor = $1`, actor); postgres.SQLState(err) != "23000" {
		t.Fatalf("UPDATE: err = %v, want SQLSTATE 23000", err)
	}
	if _, err := pool.Exec(bg, `DELETE FROM audit_events WHERE actor = $1`, actor); postgres.SQLState(err) != "23000" {
		t.Fatalf("DELETE: err = %v, want SQLSTATE 23000", err)
	}
	if _, err := pool.Exec(bg, `TRUNCATE audit_events`); postgres.SQLState(err) != "23000" {
		t.Fatalf("TRUNCATE: err = %v, want SQLSTATE 23000", err)
	}
	if got, _ := store.List(bg, audit.Filter{Actor: actor}, 0, 10); len(got) != 1 || got[0].Actor != actor {
		t.Fatalf("the event must be untouched: %+v", got)
	}
}

func TestPurgeBefore(t *testing.T) {
	store, pool := newEnv(t)
	actor := uniqueActor(t)
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	events := []audit.Event{
		{At: old, Source: "api", Action: "old_thing", Actor: actor},
		{At: base, Source: "api", Action: "new_thing", Actor: actor},
	}
	if err := store.Insert(bg, events); err != nil {
		t.Fatal(err)
	}

	n, err := store.PurgeBefore(bg, time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || n < 1 {
		t.Fatalf("PurgeBefore() = %d, %v", n, err)
	}
	left, err := store.List(bg, audit.Filter{Actor: actor}, 0, 10)
	if err != nil || len(left) != 1 || left[0].Action != "new_thing" {
		t.Fatalf("events left = %+v, %v; only the old one may be gone", left, err)
	}

	if _, err := pool.Exec(bg, `DELETE FROM audit_events WHERE actor = $1`, actor); postgres.SQLState(err) != "23000" {
		t.Fatalf("outside the retention job deleting must still be refused: %v", err)
	}
}

func TestNewRejectsANilPool(t *testing.T) {
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
	_ = strings.ToLower
}
