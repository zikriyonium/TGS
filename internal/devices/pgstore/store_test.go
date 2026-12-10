package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

var bg = context.Background()

var base = time.Date(2030, 6, 1, 10, 0, 0, 0, time.UTC)

func newStore(t *testing.T) *Store {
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
	s, err := New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func TestRegistryAgainstPostgres(t *testing.T) {
	s := newStore(t)
	prefix := "ESP32-S3-REG" + randHex(t, 4)
	a, b, c, e := devices.DeviceID(prefix+"-A"), devices.DeviceID(prefix+"-B"), devices.DeviceID(prefix+"-C"), devices.DeviceID(prefix+"-E")

	d, err := s.Register(bg, a, true, base)
	if err != nil || d.ID != a || !d.Simulated || !d.CreatedAt.Equal(base) || d.Revoked() {
		t.Fatalf("Register() = %+v, %v", d, err)
	}
	if _, err := s.Register(bg, a, false, base); apperr.CodeOf(err) != "device_exists" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("registering twice: %v", err)
	}
	if _, err := s.Register(bg, "bad", true, base); apperr.CodeOf(err) != "device_id_invalid" {
		t.Fatalf("an invalid ID: %v", err)
	}
	if _, err := s.Register(bg, c, true, time.Time{}); apperr.CodeOf(err) != "device_time_invalid" {
		t.Fatalf("a missing time: %v", err)
	}

	got, err := s.Get(bg, a)
	if err != nil || got != d {
		t.Fatalf("Get() = %+v, %v", got, err)
	}
	if _, err := s.Get(bg, devices.DeviceID(prefix+"-Z")); apperr.CodeOf(err) != "device_not_found" {
		t.Fatalf("Get() of an unknown device: %v", err)
	}

	for _, id := range []devices.DeviceID{b, c, e} {
		if _, err := s.Register(bg, id, id == c, base); err != nil {
			t.Fatalf("Register(%s) error = %v", id, err)
		}
	}

	revokedAt := base.Add(time.Hour)
	rev, err := s.Revoke(bg, b, revokedAt)
	if err != nil || !rev.Revoked() || !rev.RevokedAt.Equal(revokedAt) {
		t.Fatalf("Revoke() = %+v, %v", rev, err)
	}
	again, err := s.Revoke(bg, b, revokedAt.Add(time.Hour))
	if err != nil || !again.RevokedAt.Equal(revokedAt) {
		t.Fatalf("revoking twice must keep the first time: %+v, %v", again, err)
	}
	early, err := s.Revoke(bg, e, base.Add(-time.Hour))
	if err != nil || !early.RevokedAt.Equal(base) {
		t.Fatalf("a device cannot be revoked before it was registered: %+v, %v", early, err)
	}
	if _, err := s.Revoke(bg, devices.DeviceID(prefix+"-Z"), revokedAt); apperr.CodeOf(err) != "device_not_found" {
		t.Fatalf("revoking an unknown device: %v", err)
	}

	page, err := s.List(bg, devices.DeviceID(prefix), 3)
	if err != nil || len(page) != 3 || page[0].ID != a || page[1].ID != b || page[2].ID != c {
		t.Fatalf("List() = %+v, %v; want the devices in ID order", page, err)
	}
	if !page[1].Revoked() || page[2].Revoked() {
		t.Fatalf("List() must show the revocation state: %+v", page)
	}
	next, err := s.List(bg, b, 1)
	if err != nil || len(next) != 1 || next[0].ID != c {
		t.Fatalf("List() after %s = %+v, %v", b, next, err)
	}
	for _, limit := range []int{0, 1001} {
		if _, err := s.List(bg, "", limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestNewRejectsANilPool(t *testing.T) {
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
}
