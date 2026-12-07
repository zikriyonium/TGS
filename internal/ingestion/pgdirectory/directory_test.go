package pgdirectory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

func TestDirectoryAgainstPostgres(t *testing.T) {
	url := os.Getenv("TGS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TGS_TEST_DATABASE_URL is not set; skipping database tests")
	}
	ctx := context.Background()
	pool, err := postgres.Connect(ctx, postgres.Options{URL: url})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(pool.Close)
	dir, err := New(pool)
	if err != nil {
		t.Fatal(err)
	}

	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ToUpper(hex.EncodeToString(b))
	real := devices.DeviceID("ESP32-S3-DIR-" + suffix + "R")
	simulated := devices.DeviceID("ESP32-S3-DIR-" + suffix + "S")

	if _, err := dir.Lookup(ctx, real); apperr.CodeOf(err) != "device_not_registered" || apperr.KindOf(err) != apperr.KindNotFound {
		t.Fatalf("unknown device error = %v", err)
	}

	if err := Register(ctx, pool, real, false); err != nil {
		t.Fatal(err)
	}
	if err := Register(ctx, pool, simulated, true); err != nil {
		t.Fatal(err)
	}
	if err := Register(ctx, pool, real, true); err != nil {
		t.Fatalf("registering twice must not fail: %v", err)
	}

	info, err := dir.Lookup(ctx, real)
	if err != nil || info.Simulated || info.Revoked {
		t.Fatalf("real device = %+v, %v; a second registration must not change it", info, err)
	}
	info, err = dir.Lookup(ctx, simulated)
	if err != nil || !info.Simulated {
		t.Fatalf("simulated device = %+v, %v", info, err)
	}

	if _, err := pool.Exec(ctx, `UPDATE devices SET revoked_at = now() WHERE device_id = $1`, string(real)); err != nil {
		t.Fatal(err)
	}
	if info, err := dir.Lookup(ctx, real); err != nil || !info.Revoked {
		t.Fatalf("revoked device = %+v, %v", info, err)
	}

	if err := Register(ctx, pool, "bad", false); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("invalid device ID error = %v", err)
	}
}
