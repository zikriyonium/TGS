package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/commands"
	"github.com/zikriyonium/TGS/internal/devices"
	devicespg "github.com/zikriyonium/TGS/internal/devices/pgstore"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
)

var bg = context.Background()

var base = time.Date(2030, 10, 1, 10, 0, 0, 0, time.UTC)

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
		ID: id, Code: stations.StationCode("TANZILCM" + suffix), Name: "CM" + suffix,
		Village: "V", District: "Ballia", State: "Uttar Pradesh", CreatedAt: base.Add(-24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("creating a station: %v", err)
	}
	return id
}

func (e *env) device(t *testing.T) devices.DeviceID {
	t.Helper()
	reg, err := devicespg.New(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	id := devices.DeviceID("ESP32-S3-CMD-" + randHex(t, 6))
	if _, err := reg.Register(bg, id, true, base.Add(-24*time.Hour)); err != nil {
		t.Fatalf("registering a device: %v", err)
	}
	return id
}

func newCommand(st stations.StationID, dev devices.DeviceID, typ commands.Type, params map[string]any) commands.NewCommand {
	return commands.NewCommand{Device: dev, Station: st, Type: typ, Params: params, By: "admin-1", At: base, Expires: base.Add(time.Hour), MaxOpen: 20}
}

func TestCreateNumbersTheCommandsOfADevice(t *testing.T) {
	e := newEnv(t)
	st, dev, other := e.station(t), e.device(t), e.device(t)

	a, err := e.store.Create(bg, newCommand(st, dev, commands.TypeSetSamplingInterval, map[string]any{"interval_s": int64(30)}))
	if err != nil || a.Seq != 1 || a.Status != commands.StatusPending || a.Device != dev || a.Station != st || a.CreatedBy != "admin-1" ||
		!a.CreatedAt.Equal(base) || !a.ExpiresAt.Equal(base.Add(time.Hour)) || !a.NextAttempt.Equal(base) || !commands.ValidID(a.ID) || a.RowID == 0 {
		t.Fatalf("first command = %+v, %v", a, err)
	}
	if a.Params["interval_s"] != float64(30) {
		t.Fatalf("params = %v", a.Params)
	}
	b, err := e.store.Create(bg, newCommand(st, dev, commands.TypeReboot, nil))
	if err != nil || b.Seq != 2 || b.ID == a.ID || len(b.Params) != 0 {
		t.Fatalf("second command = %+v, %v", b, err)
	}
	if c, err := e.store.Create(bg, newCommand(st, other, commands.TypeSyncClock, nil)); err != nil || c.Seq != 1 {
		t.Fatalf("another device counts on its own: %+v, %v", c, err)
	}

	bad := newCommand(st, dev, "format_disk", nil)
	if _, err := e.store.Create(bg, bad); apperr.CodeOf(err) != "command_invalid" {
		t.Fatalf("an unknown type: %v", err)
	}
	unknown, _ := stations.NewStationID(nil, nil)
	if _, err := e.store.Create(bg, newCommand(unknown, dev, commands.TypeReboot, nil)); apperr.CodeOf(err) != "station_not_found" {
		t.Fatalf("an unknown station: %v", err)
	}
}

func TestSequenceNumbersAreUniqueUnderConcurrency(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)

	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := make(map[uint64]bool)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := e.store.Create(bg, newCommand(st, dev, commands.TypeSyncClock, nil))
			if err != nil {
				t.Errorf("Create() error = %v", err)
				return
			}
			mu.Lock()
			seen[c.Seq] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	for seq := uint64(1); seq <= 10; seq++ {
		if !seen[seq] {
			t.Fatalf("sequence numbers = %v; want 1 to 10 each once", seen)
		}
	}
}

func TestTheQueueLimit(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)

	var first commands.Command
	for i := 0; i < 3; i++ {
		n := newCommand(st, dev, commands.TypeSyncClock, nil)
		n.MaxOpen = 3
		c, err := e.store.Create(bg, n)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = c
		}
	}
	n := newCommand(st, dev, commands.TypeSyncClock, nil)
	n.MaxOpen = 3
	if _, err := e.store.Create(bg, n); apperr.CodeOf(err) != "command_queue_full" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("the fourth command: %v", err)
	}
	if _, err := e.store.Cancel(bg, st, first.ID, "admin-1", base); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Create(bg, n); err != nil {
		t.Fatalf("a cancelled command frees a place: %v", err)
	}
}

func TestGetListAndCancel(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)
	a, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeReboot, nil))
	b, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeSyncClock, nil))
	c, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeSetMaintenance, map[string]any{"enabled": true}))

	got, err := e.store.Get(bg, st, b.ID)
	if err != nil || got.ID != b.ID || got.Type != commands.TypeSyncClock {
		t.Fatalf("Get() = %+v, %v", got, err)
	}
	if _, err := e.store.Get(bg, e.station(t), b.ID); apperr.CodeOf(err) != "command_not_found" {
		t.Fatalf("Get() through another station: %v", err)
	}
	for _, id := range []string{"not-an-id", "00000000-0000-4000-8000-0000000000ff"} {
		if _, err := e.store.Get(bg, st, id); apperr.CodeOf(err) != "command_not_found" {
			t.Errorf("Get(%q) = %v", id, err)
		}
	}

	list, err := e.store.List(bg, st, 0, 10)
	if err != nil || len(list) != 3 || list[0].ID != c.ID || list[2].ID != a.ID {
		t.Fatalf("List() = %+v, %v", list, err)
	}
	older, err := e.store.List(bg, st, c.RowID, 10)
	if err != nil || len(older) != 2 || older[0].ID != b.ID {
		t.Fatalf("List() before the newest = %+v, %v", older, err)
	}
	if one, err := e.store.List(bg, st, 0, 1); err != nil || len(one) != 1 || one[0].ID != c.ID {
		t.Fatalf("limit 1 = %+v, %v", one, err)
	}
	if none, err := e.store.List(bg, e.station(t), 0, 10); err != nil || len(none) != 0 {
		t.Fatalf("another station = %+v, %v", none, err)
	}
	for _, limit := range []int{0, 501} {
		if _, err := e.store.List(bg, st, 0, limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}

	cancelled, err := e.store.Cancel(bg, st, a.ID, "admin-1", base)
	if err != nil || cancelled.Status != commands.StatusCancelled {
		t.Fatalf("Cancel() = %+v, %v", cancelled, err)
	}
	if again, err := e.store.Cancel(bg, st, a.ID, "admin-1", base); err != nil || again.Status != commands.StatusCancelled {
		t.Fatalf("cancelling twice: %+v, %v", again, err)
	}
	if _, err := e.store.Cancel(bg, e.station(t), b.ID, "admin-1", base); apperr.CodeOf(err) != "command_not_found" {
		t.Fatalf("cancelling through another station: %v", err)
	}
	if _, _, err := e.store.Ack(bg, dev, commands.Ack{ID: b.ID, Status: commands.AckOK}, base); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Cancel(bg, st, b.ID, "admin-1", base); apperr.CodeOf(err) != "command_not_cancellable" {
		t.Fatalf("cancelling an answered command: %v", err)
	}
}

func TestDueSendAndExpire(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)
	c, err := e.store.Create(bg, newCommand(st, dev, commands.TypeReboot, nil))
	if err != nil {
		t.Fatal(err)
	}

	mine := func(at time.Time) []commands.Command {
		t.Helper()
		due, err := e.store.Due(bg, at, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var out []commands.Command
		for _, d := range due {
			if d.Station == st {
				out = append(out, d)
			}
		}
		return out
	}

	if got := mine(base.Add(-time.Second)); len(got) != 0 {
		t.Fatalf("due before its time: %+v", got)
	}
	if got := mine(base); len(got) != 1 || got[0].ID != c.ID {
		t.Fatalf("due = %+v", got)
	}

	if err := e.store.MarkSent(bg, c.ID, base, base.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := mine(base.Add(10 * time.Second)); len(got) != 0 {
		t.Fatalf("a sent command is not due before the retry time: %+v", got)
	}
	got := mine(base.Add(30 * time.Second))
	if len(got) != 1 || got[0].Status != commands.StatusSent || got[0].Attempts != 1 || !got[0].SentAt.Equal(base) {
		t.Fatalf("after the retry time = %+v", got)
	}

	if got := mine(base.Add(2 * time.Hour)); len(got) != 0 {
		t.Fatalf("an expired command is not due: %+v", got)
	}
	n, err := e.store.ExpireDue(bg, base.Add(2*time.Hour))
	if err != nil || n < 1 {
		t.Fatalf("ExpireDue() = %d, %v", n, err)
	}
	if expired, _ := e.store.Get(bg, st, c.ID); expired.Status != commands.StatusExpired {
		t.Fatalf("status = %s, want expired", expired.Status)
	}
	if err := e.store.MarkSent(bg, c.ID, base, base); err != nil {
		t.Fatal(err)
	}
	if still, _ := e.store.Get(bg, st, c.ID); still.Status != commands.StatusExpired {
		t.Fatalf("an expired command must stay expired, got %s", still.Status)
	}
	if _, err := e.store.Due(bg, base, 0); apperr.CodeOf(err) != "limit_invalid" {
		t.Fatalf("limit 0: %v", err)
	}
}

func TestMarkFailed(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)
	c, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeReboot, nil))

	if err := e.store.MarkFailed(bg, c.ID, base, strings.Repeat("d", 500)); err != nil {
		t.Fatalf("MarkFailed() error = %v (the detail must be cut to fit)", err)
	}
	got, _ := e.store.Get(bg, st, c.ID)
	if got.Status != commands.StatusFailed || len(got.Detail) != 200 {
		t.Fatalf("command = %+v", got)
	}
}

func TestAck(t *testing.T) {
	e := newEnv(t)
	st, dev, other := e.station(t), e.device(t), e.device(t)
	c, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeReboot, nil))
	if err := e.store.MarkSent(bg, c.ID, base, base.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}

	if _, _, err := e.store.Ack(bg, other, commands.Ack{ID: c.ID, Status: commands.AckOK}, base); apperr.CodeOf(err) != "command_not_found" {
		t.Fatalf("an answer from another device: %v", err)
	}
	if _, _, err := e.store.Ack(bg, dev, commands.Ack{ID: "00000000-0000-4000-8000-0000000000ff", Status: commands.AckOK}, base); apperr.CodeOf(err) != "command_not_found" {
		t.Fatalf("an answer to an unknown command: %v", err)
	}

	answered, applied, err := e.store.Ack(bg, dev, commands.Ack{ID: c.ID, Status: commands.AckRejected, Detail: "not now"}, base.Add(time.Minute))
	if err != nil || !applied || answered.Status != commands.StatusRejected || answered.Detail != "not now" || !answered.AckedAt.Equal(base.Add(time.Minute)) {
		t.Fatalf("Ack() = %+v, %v, %v", answered, applied, err)
	}
	again, applied, err := e.store.Ack(bg, dev, commands.Ack{ID: c.ID, Status: commands.AckOK}, base.Add(2*time.Minute))
	if err != nil || applied || again.Status != commands.StatusRejected {
		t.Fatalf("a second answer must change nothing: %+v, %v, %v", again, applied, err)
	}

	ok, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeSyncClock, nil))
	if done, applied, err := e.store.Ack(bg, dev, commands.Ack{ID: ok.ID, Status: commands.AckOK}, base); err != nil || !applied || done.Status != commands.StatusAcked {
		t.Fatalf("ok answer = %+v, %v, %v", done, applied, err)
	}
	failed, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeSyncClock, nil))
	if done, applied, err := e.store.Ack(bg, dev, commands.Ack{ID: failed.ID, Status: commands.AckFailed}, base); err != nil || !applied || done.Status != commands.StatusFailed {
		t.Fatalf("failed answer = %+v, %v, %v", done, applied, err)
	}
}

func TestPurge(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)
	open, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeReboot, nil))
	done, _ := e.store.Create(bg, newCommand(st, dev, commands.TypeSyncClock, nil))
	if _, _, err := e.store.Ack(bg, dev, commands.Ack{ID: done.ID, Status: commands.AckOK}, base); err != nil {
		t.Fatal(err)
	}

	n, err := e.store.PurgeFinishedBefore(bg, base.Add(24*time.Hour))
	if err != nil || n < 1 {
		t.Fatalf("PurgeFinishedBefore() = %d, %v", n, err)
	}
	if _, err := e.store.Get(bg, st, done.ID); apperr.CodeOf(err) != "command_not_found" {
		t.Fatalf("a finished command must be gone: %v", err)
	}
	if _, err := e.store.Get(bg, st, open.ID); err != nil {
		t.Fatalf("an open command must stay: %v", err)
	}
}

func TestNewRejectsANilPool(t *testing.T) {
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
}
