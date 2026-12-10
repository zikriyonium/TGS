package devices

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

var registryNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func TestMemoryRegistryLifecycle(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryRegistry()

	d, err := r.Register(ctx, "ESP32-S3-REG-0001", true, registryNow)
	if err != nil || d.ID != "ESP32-S3-REG-0001" || !d.Simulated || !d.CreatedAt.Equal(registryNow) || d.Revoked() {
		t.Fatalf("Register() = %+v, %v", d, err)
	}

	if _, err := r.Register(ctx, "ESP32-S3-REG-0001", false, registryNow); apperr.CodeOf(err) != "device_exists" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("registering twice: %v", err)
	}
	if _, err := r.Register(ctx, "bad", true, registryNow); apperr.CodeOf(err) != "device_id_invalid" {
		t.Fatalf("an invalid ID: %v", err)
	}
	if _, err := r.Register(ctx, "ESP32-S3-REG-0002", true, time.Time{}); apperr.CodeOf(err) != "device_time_invalid" {
		t.Fatalf("a missing time: %v", err)
	}

	got, err := r.Get(ctx, "ESP32-S3-REG-0001")
	if err != nil || got != d {
		t.Fatalf("Get() = %+v, %v", got, err)
	}
	if _, err := r.Get(ctx, "ESP32-S3-REG-0099"); apperr.CodeOf(err) != "device_not_found" {
		t.Fatalf("Get() of an unknown device: %v", err)
	}
}

func TestMemoryRegistryRevoke(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryRegistry()
	if _, err := r.Register(ctx, "ESP32-S3-REG-0001", true, registryNow); err != nil {
		t.Fatal(err)
	}

	revokedAt := registryNow.Add(time.Hour)
	d, err := r.Revoke(ctx, "ESP32-S3-REG-0001", revokedAt)
	if err != nil || !d.Revoked() || !d.RevokedAt.Equal(revokedAt) {
		t.Fatalf("Revoke() = %+v, %v", d, err)
	}

	again, err := r.Revoke(ctx, "ESP32-S3-REG-0001", revokedAt.Add(time.Hour))
	if err != nil || !again.RevokedAt.Equal(revokedAt) {
		t.Fatalf("revoking twice must keep the first time: %+v, %v", again, err)
	}

	if _, err := r.Revoke(ctx, "ESP32-S3-REG-0099", revokedAt); apperr.CodeOf(err) != "device_not_found" {
		t.Fatalf("revoking an unknown device: %v", err)
	}

	if _, err := r.Register(ctx, "ESP32-S3-REG-0002", false, registryNow); err != nil {
		t.Fatal(err)
	}
	early, err := r.Revoke(ctx, "ESP32-S3-REG-0002", registryNow.Add(-time.Hour))
	if err != nil || !early.RevokedAt.Equal(registryNow) {
		t.Fatalf("a device cannot be revoked before it was registered: %+v, %v", early, err)
	}
}

func TestMemoryRegistryList(t *testing.T) {
	ctx := context.Background()
	r := NewMemoryRegistry()
	for _, id := range []DeviceID{"ESP32-S3-REG-0003", "ESP32-S3-REG-0001", "ESP32-S3-REG-0002"} {
		if _, err := r.Register(ctx, id, true, registryNow); err != nil {
			t.Fatal(err)
		}
	}

	all, err := r.List(ctx, "", 10)
	if err != nil || len(all) != 3 || all[0].ID != "ESP32-S3-REG-0001" || all[2].ID != "ESP32-S3-REG-0003" {
		t.Fatalf("List() = %+v, %v; want the devices ordered by ID", all, err)
	}

	first, err := r.List(ctx, "", 2)
	if err != nil || len(first) != 2 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	rest, err := r.List(ctx, first[1].ID, 2)
	if err != nil || len(rest) != 1 || rest[0].ID != "ESP32-S3-REG-0003" {
		t.Fatalf("second page = %+v, %v", rest, err)
	}

	for _, limit := range []int{0, -1, 1001} {
		if _, err := r.List(ctx, "", limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestMemoryRegistryHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := NewMemoryRegistry()

	if _, err := r.Register(ctx, "ESP32-S3-REG-0001", true, registryNow); !errors.Is(err, context.Canceled) {
		t.Errorf("Register() error = %v", err)
	}
	if _, err := r.Get(ctx, "ESP32-S3-REG-0001"); !errors.Is(err, context.Canceled) {
		t.Errorf("Get() error = %v", err)
	}
	if _, err := r.List(ctx, "", 10); !errors.Is(err, context.Canceled) {
		t.Errorf("List() error = %v", err)
	}
}

func TestRevokedReportsTheState(t *testing.T) {
	if (Device{}).Revoked() {
		t.Error("a device without a revocation time is not revoked")
	}
	if !(Device{RevokedAt: registryNow}).Revoked() {
		t.Error("a device with a revocation time is revoked")
	}
}
