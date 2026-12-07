package ingestion

import (
	"context"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

func TestMemoryDirectory(t *testing.T) {
	ctx := context.Background()
	dir := NewMemoryDirectory()

	if _, err := dir.Lookup(ctx, testDevice); apperr.CodeOf(err) != "device_not_registered" || apperr.KindOf(err) != apperr.KindNotFound {
		t.Fatalf("unknown device error = %v", err)
	}

	dir.Register(testDevice, true)
	info, err := dir.Lookup(ctx, testDevice)
	if err != nil || !info.Simulated || info.Revoked {
		t.Fatalf("Lookup() = %+v, %v", info, err)
	}

	dir.Revoke(testDevice)
	info, _ = dir.Lookup(ctx, testDevice)
	if !info.Revoked || !info.Simulated {
		t.Fatalf("a revoked device keeps its flags: %+v", info)
	}
}

type countingDirectory struct {
	inner Directory
	calls int
}

func (c *countingDirectory) Lookup(ctx context.Context, id devices.DeviceID) (DeviceInfo, error) {
	c.calls++
	return c.inner.Lookup(ctx, id)
}

func TestCachedDirectoryCachesForTheTTL(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryDirectory()
	mem.Register(testDevice, false)
	counter := &countingDirectory{inner: mem}
	clk := clock.NewFake(testNow)

	dir, err := NewCachedDirectory(counter, clk, time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ {
		if _, err := dir.Lookup(ctx, testDevice); err != nil {
			t.Fatal(err)
		}
	}
	if counter.calls != 1 {
		t.Fatalf("inner lookups = %d, want 1 within the TTL", counter.calls)
	}

	mem.Revoke(testDevice)
	if info, _ := dir.Lookup(ctx, testDevice); info.Revoked {
		t.Fatal("a revocation must not be visible before the TTL ends")
	}

	clk.Advance(61 * time.Second)
	info, err := dir.Lookup(ctx, testDevice)
	if err != nil || !info.Revoked || counter.calls != 2 {
		t.Fatalf("after the TTL: info=%+v err=%v calls=%d; want revoked and 2 calls", info, err, counter.calls)
	}
}

func TestCachedDirectoryDoesNotCacheFailures(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryDirectory()
	counter := &countingDirectory{inner: mem}
	dir, err := NewCachedDirectory(counter, clock.NewFake(testNow), time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := dir.Lookup(ctx, testDevice); apperr.CodeOf(err) != "device_not_registered" {
		t.Fatalf("error = %v", err)
	}
	mem.Register(testDevice, true)
	if _, err := dir.Lookup(ctx, testDevice); err != nil {
		t.Fatalf("a device registered after a failed lookup must be found at once: %v", err)
	}
	if counter.calls != 2 {
		t.Fatalf("inner lookups = %d, want 2", counter.calls)
	}
}

func TestCachedDirectoryIsBounded(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryDirectory()
	a, b := devices.DeviceID("ESP32-S3-SIM-00000A"), devices.DeviceID("ESP32-S3-SIM-00000B")
	mem.Register(a, true)
	mem.Register(b, true)
	counter := &countingDirectory{inner: mem}
	dir, err := NewCachedDirectory(counter, clock.NewFake(testNow), time.Minute, 1)
	if err != nil {
		t.Fatal(err)
	}

	for _, id := range []devices.DeviceID{a, b, a} {
		if _, err := dir.Lookup(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if counter.calls != 3 {
		t.Fatalf("with room for one entry every lookup reaches the inner directory, got %d calls", counter.calls)
	}
}

func TestNewCachedDirectoryValidation(t *testing.T) {
	if _, err := NewCachedDirectory(nil, nil, time.Minute, 1); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("nil inner error = %v", err)
	}
	if _, err := NewCachedDirectory(NewMemoryDirectory(), nil, 0, 1); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("zero TTL error = %v", err)
	}
	if _, err := NewCachedDirectory(NewMemoryDirectory(), nil, time.Minute, 0); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("zero size error = %v", err)
	}
}
