package commands

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

var bg = context.Background()

var svcNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

const cmdDevice devices.DeviceID = "ESP32-S3-CMD-000001"

const otherDevice devices.DeviceID = "ESP32-S3-CMD-000002"

type published struct {
	topic   string
	qos     byte
	payload []byte
}

type fakePublisher struct {
	mu   sync.Mutex
	sent []published
	err  error
}

func (f *fakePublisher) Publish(_ context.Context, topic string, qos byte, payload []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, published{topic: topic, qos: qos, payload: payload})
	return nil
}

func (f *fakePublisher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func (f *fakePublisher) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

type fixture struct {
	svc   *Service
	store *MemoryStore
	repo  *stations.MemoryRepository
	pub   *fakePublisher
	clk   *clock.Fake
	st    stations.StationID
	other stations.StationID
}

func addStation(t *testing.T, repo *stations.MemoryRepository, code string, dev devices.DeviceID) stations.StationID {
	t.Helper()
	id, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = repo.Create(bg, stations.Station{
		ID: id, Code: stations.StationCode(code), Name: code[6:], Village: "Village", District: code,
		State: "Uttar Pradesh", CreatedAt: svcNow.Add(-48 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.BindDevice(bg, stations.Binding{StationID: id, DeviceID: dev, From: svcNow.Add(-24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return id
}

func newFixture(t *testing.T, mutate func(*Config)) *fixture {
	t.Helper()
	repo := stations.NewMemoryRepository()
	f := &fixture{
		store: NewMemoryStore(),
		repo:  repo,
		pub:   &fakePublisher{},
		clk:   clock.NewFake(svcNow),
		st:    addStation(t, repo, "TANZILCMDA", cmdDevice),
		other: addStation(t, repo, "TANZILCMDB", otherDevice),
	}
	cfg := Config{Store: f.store, Stations: repo, Publisher: f.pub, Clock: f.clk}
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

func (f *fixture) issue(t *testing.T, typ Type, params map[string]any) Command {
	t.Helper()
	c, err := f.svc.Issue(bg, "admin-1", f.st, typ, params, 0)
	if err != nil {
		t.Fatalf("Issue(%s) error = %v", typ, err)
	}
	return c
}

func (f *fixture) ackMessage(dev devices.DeviceID, id, status string) error {
	topic := "tgs/v1/devices/" + string(dev) + "/command-acks"
	payload, _ := json.Marshal(map[string]any{"v": 1, "id": id, "status": status, "detail": "ok then"})
	return f.svc.HandleAck(bg, topic, payload)
}

func (f *fixture) status(t *testing.T, id string) Status {
	t.Helper()
	c, err := f.svc.Get(bg, f.st, id)
	if err != nil {
		t.Fatal(err)
	}
	return c.Status
}

func TestIssueResolvesTheCurrentDevice(t *testing.T) {
	f := newFixture(t, nil)

	first := f.issue(t, TypeSetSamplingInterval, map[string]any{"interval_s": float64(30)})
	if first.Device != cmdDevice || first.Station != f.st || first.Seq != 1 || first.Status != StatusPending || first.Type != TypeSetSamplingInterval ||
		first.Params["interval_s"] != int64(30) || first.CreatedBy != "admin-1" || !first.ExpiresAt.Equal(svcNow.Add(time.Hour)) || !ValidID(first.ID) {
		t.Fatalf("first command = %+v", first)
	}
	second := f.issue(t, TypeReboot, nil)
	if second.Seq != 2 || second.ID == first.ID {
		t.Fatalf("second command = %+v; the sequence number must count up", second)
	}

	other, err := f.svc.Issue(bg, "admin-1", f.other, TypeReboot, nil, 5*time.Minute)
	if err != nil || other.Device != otherDevice || other.Seq != 1 || !other.ExpiresAt.Equal(svcNow.Add(5*time.Minute)) {
		t.Fatalf("a command for another station = %+v, %v; every device counts on its own", other, err)
	}

	// After a device replacement the new device gets the commands.
	f.clk.Advance(time.Hour)
	const replacement devices.DeviceID = "ESP32-S3-CMD-000003"
	if err := f.repo.ReplaceDevice(bg, f.st, replacement, f.clk.Now()); err != nil {
		t.Fatal(err)
	}
	f.clk.Advance(time.Minute)
	if c := f.issue(t, TypeSyncClock, nil); c.Device != replacement || c.Seq != 1 {
		t.Fatalf("command after a replacement = %+v", c)
	}
}

func TestIssueRefusals(t *testing.T) {
	f := newFixture(t, nil)

	tests := []struct {
		name   string
		actor  string
		typ    Type
		params map[string]any
		ttl    time.Duration
		code   string
	}{
		{"nobody who issues", "", TypeReboot, nil, 0, "actor_invalid"},
		{"unknown type", "admin-1", "format_disk", nil, 0, "command_type_invalid"},
		{"bad parameters", "admin-1", TypeSetSamplingInterval, map[string]any{"interval_s": 1}, 0, "command_params_invalid"},
		{"time to live too short", "admin-1", TypeReboot, nil, time.Second, "command_ttl_invalid"},
		{"time to live too long", "admin-1", TypeReboot, nil, 25 * time.Hour, "command_ttl_invalid"},
		{"negative time to live", "admin-1", TypeReboot, nil, -time.Hour, "command_ttl_invalid"},
	}
	for _, tt := range tests {
		if _, err := f.svc.Issue(bg, tt.actor, f.st, tt.typ, tt.params, tt.ttl); apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: err = %v, want %s", tt.name, err, tt.code)
		}
	}

	unknown, _ := stations.NewStationID(nil, nil)
	if _, err := f.svc.Issue(bg, "admin-1", unknown, TypeReboot, nil, 0); apperr.KindOf(err) != apperr.KindNotFound {
		t.Errorf("an unknown station: %v", err)
	}

	f.clk.Advance(time.Hour)
	if _, err := f.svc.CloseStationForTest(f.repo, f.st, f.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Issue(bg, "admin-1", f.st, TypeReboot, nil, 0); apperr.CodeOf(err) != "station_has_no_device" {
		t.Errorf("a station without a device: %v", err)
	}
}

func TestTheQueueOfADeviceIsBounded(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxOpenPerDevice = 3 })
	var ids []string
	for i := 0; i < 3; i++ {
		ids = append(ids, f.issue(t, TypeSyncClock, nil).ID)
	}

	if _, err := f.svc.Issue(bg, "admin-1", f.st, TypeSyncClock, nil, 0); apperr.CodeOf(err) != "command_queue_full" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("the fourth command: %v", err)
	}
	if _, err := f.svc.Issue(bg, "admin-1", f.other, TypeSyncClock, nil, 0); err != nil {
		t.Fatalf("another device has its own queue: %v", err)
	}

	if _, err := f.svc.Cancel(bg, "admin-1", f.st, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Issue(bg, "admin-1", f.st, TypeSyncClock, nil, 0); err != nil {
		t.Fatalf("a cancelled command frees a place: %v", err)
	}
}

func TestDispatchSendsAndResendsUntilTheLimit(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxAttempts = 3 })
	c := f.issue(t, TypeSetSamplingInterval, map[string]any{"interval_s": 30})

	res, err := f.svc.Dispatch(bg)
	if err != nil || res != (DispatchResult{Sent: 1}) {
		t.Fatalf("first dispatch = %+v, %v", res, err)
	}
	if f.pub.count() != 1 {
		t.Fatalf("published %d messages, want 1", f.pub.count())
	}
	msg := f.pub.sent[0]
	if msg.topic != "tgs/v1/devices/ESP32-S3-CMD-000001/commands" || msg.qos != 1 {
		t.Fatalf("published to %q at QoS %d", msg.topic, msg.qos)
	}
	var wire map[string]any
	if err := json.Unmarshal(msg.payload, &wire); err != nil || wire["id"] != c.ID || wire["seq"] != float64(1) || wire["type"] != "set_sampling_interval" {
		t.Fatalf("payload = %s (%v)", msg.payload, err)
	}
	if got := f.status(t, c.ID); got != StatusSent {
		t.Fatalf("status = %s, want sent", got)
	}

	if res, _ := f.svc.Dispatch(bg); res != (DispatchResult{}) {
		t.Fatalf("nothing is due before the retry interval has passed: %+v", res)
	}

	f.clk.Advance(30 * time.Second)
	if res, _ := f.svc.Dispatch(bg); res != (DispatchResult{Resent: 1}) {
		t.Fatalf("second dispatch = %+v", res)
	}
	var again map[string]any
	if err := json.Unmarshal(f.pub.sent[1].payload, &again); err != nil || again["id"] != c.ID || again["seq"] != wire["seq"] {
		t.Fatalf("a resent command keeps its ID and sequence number: %v", again)
	}

	f.clk.Advance(30 * time.Second)
	if res, _ := f.svc.Dispatch(bg); res != (DispatchResult{Resent: 1}) {
		t.Fatalf("third dispatch = %+v", res)
	}

	f.clk.Advance(30 * time.Second)
	if res, _ := f.svc.Dispatch(bg); res != (DispatchResult{Failed: 1}) {
		t.Fatalf("after the third send the command must fail: %+v", res)
	}
	if f.pub.count() != 3 {
		t.Fatalf("published %d messages, want 3", f.pub.count())
	}
	got, err := f.svc.Get(bg, f.st, c.ID)
	if err != nil || got.Status != StatusFailed || got.Detail != "no acknowledgement" || got.Attempts != 3 {
		t.Fatalf("command = %+v, %v", got, err)
	}
}

func TestAnAnswerEndsTheCommand(t *testing.T) {
	f := newFixture(t, nil)
	c := f.issue(t, TypeReboot, nil)
	if _, err := f.svc.Dispatch(bg); err != nil {
		t.Fatal(err)
	}

	if err := f.ackMessage(cmdDevice, c.ID, "ok"); err != nil {
		t.Fatalf("HandleAck() error = %v", err)
	}
	got, err := f.svc.Get(bg, f.st, c.ID)
	if err != nil || got.Status != StatusAcked || got.Detail != "ok then" || !got.AckedAt.Equal(svcNow) {
		t.Fatalf("command = %+v, %v", got, err)
	}

	if err := f.ackMessage(cmdDevice, c.ID, "failed"); err != nil {
		t.Fatal(err)
	}
	if got := f.status(t, c.ID); got != StatusAcked {
		t.Fatalf("a second answer must change nothing, status = %s", got)
	}

	f.clk.Advance(time.Minute)
	if res, _ := f.svc.Dispatch(bg); res != (DispatchResult{}) {
		t.Fatalf("an answered command is not sent again: %+v", res)
	}
}

func TestRejectedAndFailedAnswers(t *testing.T) {
	f := newFixture(t, nil)
	a, b := f.issue(t, TypeReboot, nil), f.issue(t, TypeSyncClock, nil)

	if err := f.ackMessage(cmdDevice, a.ID, "rejected"); err != nil {
		t.Fatal(err)
	}
	if err := f.ackMessage(cmdDevice, b.ID, "failed"); err != nil {
		t.Fatal(err)
	}
	if f.status(t, a.ID) != StatusRejected || f.status(t, b.ID) != StatusFailed {
		t.Fatalf("statuses = %s and %s", f.status(t, a.ID), f.status(t, b.ID))
	}
	if res, _ := f.svc.Dispatch(bg); res.Sent != 0 {
		t.Fatalf("answered commands must not be sent: %+v", res)
	}
}

func TestAnAnswerFromAnotherDeviceIsIgnored(t *testing.T) {
	f := newFixture(t, nil)
	c := f.issue(t, TypeReboot, nil)
	if _, err := f.svc.Dispatch(bg); err != nil {
		t.Fatal(err)
	}

	if err := f.ackMessage(otherDevice, c.ID, "ok"); err != nil {
		t.Fatalf("HandleAck() error = %v; an answer that cannot be used is acknowledged and dropped", err)
	}
	if got := f.status(t, c.ID); got != StatusSent {
		t.Fatalf("status = %s; a device must not answer another device's command", got)
	}
}

func TestUnusableMessagesAreIgnored(t *testing.T) {
	f := newFixture(t, nil)
	c := f.issue(t, TypeReboot, nil)
	topic := "tgs/v1/devices/ESP32-S3-CMD-000001/command-acks"

	cases := map[string]func() error{
		"bad topic":       func() error { return f.svc.HandleAck(bg, "tgs/v1/devices/x/command-acks", []byte(`{}`)) },
		"wrong topic":     func() error { return f.svc.HandleAck(bg, "tgs/v1/devices/ESP32-S3-CMD-000001/telemetry", []byte(`{}`)) },
		"not JSON":        func() error { return f.svc.HandleAck(bg, topic, []byte(`nope`)) },
		"unknown command": func() error { return f.ackMessage(cmdDevice, "00000000-0000-4000-8000-0000000000ff", "ok") },
		"unknown status":  func() error { return f.ackMessage(cmdDevice, c.ID, "maybe") },
	}
	for name, run := range cases {
		if err := run(); err != nil {
			t.Errorf("%s: HandleAck() = %v, want nil so the message is acknowledged", name, err)
		}
	}
	if got := f.status(t, c.ID); got != StatusPending {
		t.Fatalf("status = %s; nothing may have changed", got)
	}
}

type failingAck struct {
	*MemoryStore
}

func (failingAck) Ack(context.Context, devices.DeviceID, Ack, time.Time) (Command, bool, error) {
	return Command{}, false, apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")
}

func TestAStoreFailureLeavesTheAnswerUnacknowledged(t *testing.T) {
	repo := stations.NewMemoryRepository()
	svc, err := NewService(Config{Store: failingAck{NewMemoryStore()}, Stations: repo, Clock: clock.NewFake(svcNow)})
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"v":1,"id":"00000000-0000-4000-8000-000000000001","status":"ok"}`)
	if err := svc.HandleAck(bg, "tgs/v1/devices/ESP32-S3-CMD-000001/command-acks", payload); apperr.CodeOf(err) != "db_down" {
		t.Fatalf("err = %v; a failing store must make the message come again", err)
	}
}

func TestCommandsExpire(t *testing.T) {
	f := newFixture(t, nil)
	c, err := f.svc.Issue(bg, "admin-1", f.st, TypeReboot, nil, time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	f.clk.Advance(2 * time.Minute)
	res, err := f.svc.Dispatch(bg)
	if err != nil || res != (DispatchResult{Expired: 1}) {
		t.Fatalf("Dispatch() = %+v, %v", res, err)
	}
	if f.pub.count() != 0 {
		t.Fatal("an expired command must not be sent")
	}
	if got := f.status(t, c.ID); got != StatusExpired {
		t.Fatalf("status = %s, want expired", got)
	}
	if err := f.ackMessage(cmdDevice, c.ID, "ok"); err != nil || f.status(t, c.ID) != StatusExpired {
		t.Fatalf("a late answer must not revive an expired command (%v, status %s)", err, f.status(t, c.ID))
	}
}

func TestCancel(t *testing.T) {
	f := newFixture(t, nil)
	c := f.issue(t, TypeReboot, nil)

	got, err := f.svc.Cancel(bg, "admin-1", f.st, c.ID)
	if err != nil || got.Status != StatusCancelled {
		t.Fatalf("Cancel() = %+v, %v", got, err)
	}
	if again, err := f.svc.Cancel(bg, "admin-1", f.st, c.ID); err != nil || again.Status != StatusCancelled {
		t.Fatalf("cancelling twice: %+v, %v", again, err)
	}
	if res, _ := f.svc.Dispatch(bg); res != (DispatchResult{}) || f.pub.count() != 0 {
		t.Fatalf("a cancelled command must not be sent: %+v", res)
	}

	done := f.issue(t, TypeSyncClock, nil)
	if err := f.ackMessage(cmdDevice, done.ID, "ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Cancel(bg, "admin-1", f.st, done.ID); apperr.CodeOf(err) != "command_not_cancellable" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("cancelling an answered command: %v", err)
	}

	for _, id := range []string{"not-an-id", "00000000-0000-4000-8000-0000000000ff"} {
		if _, err := f.svc.Cancel(bg, "admin-1", f.st, id); apperr.CodeOf(err) != "command_not_found" {
			t.Errorf("Cancel(%q) = %v", id, err)
		}
	}
	if _, err := f.svc.Cancel(bg, "admin-1", f.other, c.ID); apperr.CodeOf(err) != "command_not_found" {
		t.Errorf("cancelling through another station: %v", err)
	}
	if _, err := f.svc.Cancel(bg, "", f.st, c.ID); apperr.CodeOf(err) != "actor_invalid" {
		t.Errorf("nobody who cancels: %v", err)
	}
}

func TestAnUnreachableBrokerKeepsTheCommandDue(t *testing.T) {
	f := newFixture(t, nil)
	c := f.issue(t, TypeReboot, nil)

	f.pub.setErr(apperr.New(apperr.KindUnavailable, "mqtt_publish_failed", "broker down"))
	res, err := f.svc.Dispatch(bg)
	if err != nil || res != (DispatchResult{Errors: 1}) {
		t.Fatalf("Dispatch() = %+v, %v", res, err)
	}
	got, _ := f.svc.Get(bg, f.st, c.ID)
	if got.Status != StatusPending || got.Attempts != 0 {
		t.Fatalf("command = %+v; a failed publish must not count as an attempt", got)
	}

	f.pub.setErr(nil)
	if res, _ := f.svc.Dispatch(bg); res != (DispatchResult{Sent: 1}) {
		t.Fatalf("after the broker is back = %+v", res)
	}
}

func TestListShowsTheNewestFirst(t *testing.T) {
	f := newFixture(t, nil)
	a, b, c := f.issue(t, TypeReboot, nil), f.issue(t, TypeSyncClock, nil), f.issue(t, TypeReboot, nil)
	f.issue(t, TypeReboot, nil) // not shown: another station below
	if _, err := f.svc.Issue(bg, "admin-1", f.other, TypeReboot, nil, 0); err != nil {
		t.Fatal(err)
	}

	list, err := f.svc.List(bg, f.st, 0, 3)
	if err != nil || len(list) != 3 || list[2].ID != b.ID {
		t.Fatalf("List() = %+v, %v", list, err)
	}
	older, err := f.svc.List(bg, f.st, c.RowID, 10)
	if err != nil || len(older) != 2 || older[0].ID != b.ID || older[1].ID != a.ID {
		t.Fatalf("List() before the third = %+v, %v", older, err)
	}
	if _, err := f.svc.List(bg, f.st, 0, 0); apperr.CodeOf(err) != "limit_invalid" {
		t.Fatalf("limit 0: %v", err)
	}
}

func TestDispatchNeedsAPublisher(t *testing.T) {
	svc, err := NewService(Config{Store: NewMemoryStore(), Stations: stations.NewMemoryRepository()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Dispatch(bg); apperr.CodeOf(err) != "commands_config_invalid" {
		t.Fatalf("Dispatch() without a publisher: %v", err)
	}
}

func TestRunDispatchesAndReturnsStoreErrors(t *testing.T) {
	f := newFixture(t, nil)
	f.issue(t, TypeReboot, nil)
	if err := f.svc.Run(bg); err != nil || f.pub.count() != 1 {
		t.Fatalf("Run() = %v, published %d", err, f.pub.count())
	}
	if job := Job(f.svc, 5*time.Second); job.Name != "commands" || job.Every != 5*time.Second || job.Run == nil {
		t.Fatalf("Job() = %+v", job)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.svc.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() with a cancelled context = %v", err)
	}
}

func TestNewServiceValidation(t *testing.T) {
	store, repo := NewMemoryStore(), stations.NewMemoryRepository()
	bad := []Config{
		{Stations: repo},
		{Store: store},
		{Store: store, Stations: repo, RetryInterval: -time.Second},
		{Store: store, Stations: repo, MaxAttempts: -1},
		{Store: store, Stations: repo, DefaultTTL: time.Second},
		{Store: store, Stations: repo, DefaultTTL: 48 * time.Hour},
		{Store: store, Stations: repo, MaxOpenPerDevice: -1},
	}
	for i, cfg := range bad {
		if _, err := NewService(cfg); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("case %d: err = %v, want invalid", i, err)
		}
	}
	if _, err := NewService(Config{Store: store, Stations: repo}); err != nil {
		t.Errorf("a valid configuration was rejected: %v", err)
	}
}
