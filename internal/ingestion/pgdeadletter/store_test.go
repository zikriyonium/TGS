package pgdeadletter

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

var bg = context.Background()

func testStore(t *testing.T) (*Store, *pgxpool.Pool) {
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

func marker(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "test/" + hex.EncodeToString(b)
}

func find(t *testing.T, store *Store, topic string) []Entry {
	t.Helper()
	var found []Entry
	var after int64
	for {
		page, err := store.List(bg, after, 1000)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page {
			if e.Topic == topic {
				found = append(found, e)
			}
		}
		if len(page) < 1000 {
			return found
		}
		after = page[len(page)-1].ID
	}
}

func TestPutAndList(t *testing.T) {
	store, _ := testStore(t)
	topic := marker(t)
	at := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

	err := store.Put(bg, ingestion.DeadLetterEntry{At: at, Topic: topic, Payload: []byte(`{"v":2}`), Code: "payload_version_unsupported", Reason: "payload version is not supported"})
	if err != nil {
		t.Fatalf("Put() error = %v", err)
	}

	got := find(t, store, topic)
	if len(got) != 1 {
		t.Fatalf("entries = %+v, want 1", got)
	}
	e := got[0]
	if e.ID == 0 || !e.CreatedAt.Equal(at) || string(e.Payload) != `{"v":2}` || e.Code != "payload_version_unsupported" ||
		e.Reason != "payload version is not supported" || e.Replayed {
		t.Fatalf("stored entry = %+v", e)
	}
}

func TestPutMakesAnyMessageStorable(t *testing.T) {
	store, _ := testStore(t)

	// A topic with a NUL character and invalid UTF-8, an empty code and a nil payload.
	topic := marker(t) + "\x00\xff"
	if err := store.Put(bg, ingestion.DeadLetterEntry{Topic: topic, Reason: "r"}); err != nil {
		t.Fatalf("Put() of a hostile message error = %v", err)
	}
	cleaned := strings.ToValidUTF8(strings.ReplaceAll(topic, "\x00", "\uFFFD"), "\uFFFD")
	got := find(t, store, cleaned)
	if len(got) != 1 || got[0].Code != "unknown" || len(got[0].Payload) != 0 || !utf8.ValidString(got[0].Topic) {
		t.Fatalf("entries = %+v; want one entry with code unknown, an empty payload and a clean topic", got)
	}

	// Everything too long is cut to the limits of the table.
	long := marker(t) + strings.Repeat("é", 400)
	huge := bytes.Repeat([]byte{'x'}, 20000)
	err = store.Put(bg, ingestion.DeadLetterEntry{Topic: long, Payload: huge, Code: strings.Repeat("c", 300), Reason: strings.Repeat("r", 900)})
	if err != nil {
		t.Fatalf("Put() of oversized fields error = %v", err)
	}
	var entry Entry
	page, err := store.List(bg, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for after := int64(0); len(page) > 0; {
		for _, e := range page {
			if strings.HasPrefix(e.Topic, long[:len("test/")+12]) && len(e.Payload) == 8192 {
				entry = e
			}
			after = e.ID
		}
		if page, err = store.List(bg, after, 1000); err != nil {
			t.Fatal(err)
		}
	}
	if entry.ID == 0 {
		t.Fatal("the oversized entry was not stored")
	}
	if len(entry.Topic) > 512 || !utf8.ValidString(entry.Topic) || len(entry.Code) != 100 || len(entry.Reason) > 500 ||
		!strings.HasSuffix(entry.Reason, "(payload truncated)") {
		t.Fatalf("limits not applied: topic %d bytes, code %d, reason %q", len(entry.Topic), len(entry.Code), entry.Reason)
	}
}

func TestPurgeBefore(t *testing.T) {
	store, pool := testStore(t)
	topic := marker(t)
	old := time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, at := range []time.Time{old, time.Now()} {
		if err := store.Put(bg, ingestion.DeadLetterEntry{At: at, Topic: topic, Code: "c", Reason: "r"}); err != nil {
			t.Fatal(err)
		}
	}

	deleted, err := store.PurgeBefore(bg, time.Date(2029, 6, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || deleted < 1 {
		t.Fatalf("PurgeBefore() = %d, %v; want at least the old entry", deleted, err)
	}
	var remaining int
	if err := pool.QueryRow(bg, `SELECT count(*) FROM dead_letters WHERE topic = $1`, topic).Scan(&remaining); err != nil || remaining != 1 {
		t.Fatalf("entries left = %d (err=%v), want only the recent one", remaining, err)
	}
}

func TestListValidatesTheLimit(t *testing.T) {
	store, _ := testStore(t)
	for _, limit := range []int{0, -1, 1001} {
		if _, err := store.List(bg, 0, limit); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("limit %d: err = %v, want invalid", limit, err)
		}
	}
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
}

func TestClean(t *testing.T) {
	if got := clean("ab\x00cd", 100); got != "ab\uFFFDcd" {
		t.Errorf("NUL = %q", got)
	}
	if got := clean("ab\xffcd", 100); got != "ab\uFFFDcd" {
		t.Errorf("invalid UTF-8 = %q", got)
	}
	if got := clean("ééé", 5); got != "éé" {
		t.Errorf("a cut must not split a character, got %q", got)
	}
	if got := clean("short", 100); got != "short" {
		t.Errorf("short text must stay as is, got %q", got)
	}
}
