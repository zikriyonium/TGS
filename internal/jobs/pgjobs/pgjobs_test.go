package pgjobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

var bg = context.Background()

func testPool(t *testing.T) *pgxpool.Pool {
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
	return pool
}

func randName(t *testing.T, prefix string) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return prefix + hex.EncodeToString(b)
}

func TestStateGetAndSet(t *testing.T) {
	st, err := NewState(testPool(t))
	if err != nil {
		t.Fatal(err)
	}
	name := randName(t, "test-state-")

	if _, found, err := st.Get(bg, name); err != nil || found {
		t.Fatalf("Get() of an unknown name = found %v, err %v", found, err)
	}

	first := time.Date(2030, 3, 1, 10, 0, 0, 0, time.UTC)
	if err := st.Set(bg, name, first); err != nil {
		t.Fatal(err)
	}
	got, found, err := st.Get(bg, name)
	if err != nil || !found || !got.Equal(first) {
		t.Fatalf("Get() = %v, %v, %v; want %v", got, found, err, first)
	}

	second := first.Add(time.Hour)
	if err := st.Set(bg, name, second); err != nil {
		t.Fatalf("setting a name again must replace the value: %v", err)
	}
	if got, _, _ := st.Get(bg, name); !got.Equal(second) {
		t.Fatalf("Get() = %v, want %v", got, second)
	}

	if err := st.Set(bg, "", first); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("an empty name must be refused by the database: %v", err)
	}
}

func TestLockerGivesTheLockToOneHolderAtATime(t *testing.T) {
	locker, err := NewLocker(testPool(t))
	if err != nil {
		t.Fatal(err)
	}
	name := randName(t, "test-lock-")

	release, ok, err := locker.TryLock(bg, name)
	if err != nil || !ok {
		t.Fatalf("first TryLock() = %v, %v; want the lock", ok, err)
	}

	if _, again, err := locker.TryLock(bg, name); err != nil || again {
		t.Fatalf("a second holder must not get the lock: acquired=%v err=%v", again, err)
	}

	otherRelease, otherOK, err := locker.TryLock(bg, randName(t, "test-lock-other-"))
	if err != nil || !otherOK {
		t.Fatalf("a different name is independent: acquired=%v err=%v", otherOK, err)
	}
	otherRelease()

	release()
	release2, ok2, err := locker.TryLock(bg, name)
	if err != nil || !ok2 {
		t.Fatalf("after release the lock must be free again: acquired=%v err=%v", ok2, err)
	}
	release2()
}

func TestConstructorsRejectANilPool(t *testing.T) {
	if _, err := NewState(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("NewState(nil) error = %v", err)
	}
	if _, err := NewLocker(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("NewLocker(nil) error = %v", err)
	}
}
