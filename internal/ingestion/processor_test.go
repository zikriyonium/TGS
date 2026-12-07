package ingestion

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/retry"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

var fastRetry = retry.Policy{MaxAttempts: 3, InitialDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond, Multiplier: 2}

type fixture struct {
	proc   *Processor
	dir    *MemoryDirectory
	store  *timeseries.MemoryStore
	latest *telemetry.LatestStore
	dead   *MemoryDeadLetter
}

func newFixture(t *testing.T, wrap func(timeseries.Store) timeseries.Store) *fixture {
	t.Helper()
	f := &fixture{
		dir:    NewMemoryDirectory(),
		store:  timeseries.NewMemoryStore(),
		latest: telemetry.NewLatestStore(),
		dead:   NewMemoryDeadLetter(100),
	}
	f.dir.Register(testDevice, true)

	var store timeseries.Store = f.store
	if wrap != nil {
		store = wrap(store)
	}
	proc, err := NewProcessor(ProcessorConfig{Directory: f.dir, Store: store, Latest: f.latest, DeadLetter: f.dead, Clock: clock.NewFake(testNow.Add(time.Minute)), Retry: fastRetry})
	if err != nil {
		t.Fatalf("NewProcessor() error = %v", err)
	}
	f.proc = proc
	return f
}

func (f *fixture) send(t *testing.T, s telemetry.Sample) error {
	t.Helper()
	payload, err := EncodeTelemetry(s)
	if err != nil {
		t.Fatal(err)
	}
	return f.proc.Handle(context.Background(), TelemetryTopic(s.Key.Device), payload)
}

func (f *fixture) stored(t *testing.T) int {
	t.Helper()
	got, _, err := f.store.SyncedSamples(context.Background(), testDevice, testNow.Add(-time.Hour), testNow.Add(time.Hour), 1000)
	if err != nil {
		t.Fatal(err)
	}
	return len(got)
}

func TestHandleStoresAValidSample(t *testing.T) {
	f := newFixture(t, nil)
	if err := f.send(t, sampleFor(testDevice, 1, 1)); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}

	s := f.proc.Stats()
	if s.Received != 1 || s.Stored != 1 || s.Duplicates != 0 || s.Rejected != 0 {
		t.Fatalf("stats = %+v", s)
	}
	if f.stored(t) != 1 {
		t.Fatal("the sample was not stored")
	}
	if got, ok := f.latest.Get(testDevice); !ok || got.Key.Seq != 1 {
		t.Fatalf("live state = %+v, %v", got, ok)
	}
}

func TestHandleIgnoresDuplicates(t *testing.T) {
	f := newFixture(t, nil)
	for i := 0; i < 3; i++ {
		if err := f.send(t, sampleFor(testDevice, 1, 1)); err != nil {
			t.Fatal(err)
		}
	}
	s := f.proc.Stats()
	if s.Received != 3 || s.Stored != 1 || s.Duplicates != 2 || f.stored(t) != 1 {
		t.Fatalf("stats = %+v, stored = %d", s, f.stored(t))
	}
}

func TestHandleOrdersBySequenceAndCountsGaps(t *testing.T) {
	f := newFixture(t, nil)
	for _, seq := range []uint64{1, 3, 2, 6} {
		if err := f.send(t, sampleFor(testDevice, 1, seq)); err != nil {
			t.Fatal(err)
		}
	}

	if f.stored(t) != 4 {
		t.Fatalf("every distinct record must be stored, got %d", f.stored(t))
	}
	if got, _ := f.latest.Get(testDevice); got.Key.Seq != 6 {
		t.Fatalf("live state sequence = %d, want 6", got.Key.Seq)
	}
	// 1 -> 3 misses one record and 3 -> 6 misses two; the late 2 is stale.
	if missing := f.proc.Stats().MissingRecords; missing != 3 {
		t.Fatalf("missing records = %d, want 3", missing)
	}
}

func TestHandleAcceptsGatewayTopics(t *testing.T) {
	f := newFixture(t, nil)
	payload, err := EncodeTelemetry(sampleFor(testDevice, 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	topic := "tgs/v1/gateways/GW-001/devices/" + string(testDevice) + "/telemetry"
	if err := f.proc.Handle(context.Background(), topic, payload); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if f.proc.Stats().Stored != 1 {
		t.Fatalf("stats = %+v", f.proc.Stats())
	}
}

func TestHandleRejectsWhatCannotBeAccepted(t *testing.T) {
	ms := testNow.UnixMilli()
	valid := func() []byte { return rawPayload(ms, `{"temperature_c":27.5}`) }

	tests := []struct {
		name    string
		topic   string
		payload func() []byte
		prepare func(f *fixture)
		code    string
	}{
		{"unknown device", TelemetryTopic("ESP32-S3-SIM-000099"), valid, nil, "device_not_registered"},
		{"revoked device", TelemetryTopic(testDevice), valid, func(f *fixture) { f.dir.Revoke(testDevice) }, "device_revoked"},
		{"real device sending simulated data", TelemetryTopic(testDevice), valid, func(f *fixture) { f.dir.Register(testDevice, false) }, "simulated_flag_mismatch"},
		{"unrecognised topic", "tgs/v1/devices/x", valid, nil, "topic_invalid"},
		{"invalid device in topic", "tgs/v1/devices/lowercase/telemetry", valid, nil, "device_id_invalid"},
		{"malformed payload", TelemetryTopic(testDevice), func() []byte { return []byte("{") }, nil, "payload_invalid"},
		{"unsupported version", TelemetryTopic(testDevice), func() []byte {
			return []byte(fmt.Sprintf(`{"v":2,"boot":1,"seq":1,"ts":%d,"synced":true,"cal":1,"values":{"temperature_c":1}}`, ms))
		}, nil, "payload_version_unsupported"},
		{"unknown metric", TelemetryTopic(testDevice), func() []byte { return rawPayload(ms, `{"wind_kmh":5}`) }, nil, "metric_unknown"},
		{"value out of range", TelemetryTopic(testDevice), func() []byte { return rawPayload(ms, `{"temperature_c":500}`) }, nil, "metric_out_of_range"},
		{"clock far in the future", TelemetryTopic(testDevice), func() []byte { return rawPayload(ms+30*60*1000, `{"temperature_c":1}`) }, nil, "sample_time_in_future"},
	}
	for _, tt := range tests {
		f := newFixture(t, nil)
		if tt.prepare != nil {
			tt.prepare(f)
		}

		payload := tt.payload()
		if err := f.proc.Handle(context.Background(), tt.topic, payload); err != nil {
			t.Errorf("%s: Handle() error = %v; a rejected message must still be acknowledged", tt.name, err)
			continue
		}

		entries := f.dead.Entries()
		if len(entries) != 1 || entries[0].Code != tt.code || entries[0].Topic != tt.topic || string(entries[0].Payload) != string(payload) {
			t.Errorf("%s: dead letter = %+v, want one entry with code %s and the original message", tt.name, entries, tt.code)
		}
		s := f.proc.Stats()
		if s.Rejected != 1 || s.DeadLettered != 1 || s.Stored != 0 || f.stored(t) != 0 {
			t.Errorf("%s: stats = %+v", tt.name, s)
		}
	}
}

type failingDeadLetter struct{}

func (failingDeadLetter) Put(context.Context, DeadLetterEntry) error {
	return apperr.New(apperr.KindUnavailable, "dead_letter_down", "dead-letter store is down")
}

func TestHandleDoesNotAcknowledgeWhenTheDeadLetterStoreFails(t *testing.T) {
	proc, err := NewProcessor(ProcessorConfig{Directory: NewMemoryDirectory(), Store: timeseries.NewMemoryStore(), DeadLetter: failingDeadLetter{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Handle(context.Background(), "garbage", []byte("x")); err == nil {
		t.Fatal("a message that could not be dead-lettered must not be acknowledged")
	}
}

type flakyStore struct {
	timeseries.Store
	failures int
	calls    int
	err      error
}

func (f *flakyStore) InsertSample(ctx context.Context, s telemetry.Sample) (bool, error) {
	f.calls++
	if f.calls <= f.failures {
		return false, f.err
	}
	return f.Store.InsertSample(ctx, s)
}

func TestHandleRetriesWhileTheStoreIsUnavailable(t *testing.T) {
	flaky := &flakyStore{failures: 7, err: apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")}
	f := newFixture(t, func(s timeseries.Store) timeseries.Store {
		flaky.Store = s
		return flaky
	})

	if err := f.send(t, sampleFor(testDevice, 1, 1)); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if flaky.calls != 8 {
		t.Fatalf("store calls = %d, want 8 (7 failures, then success)", flaky.calls)
	}
	s := f.proc.Stats()
	if s.Stored != 1 || s.Rejected != 0 || len(f.dead.Entries()) != 0 {
		t.Fatalf("an outage must not lose or reject the message: %+v", s)
	}
}

func TestHandleDoesNotAcknowledgeWhenShutdownInterruptsRetries(t *testing.T) {
	always := &flakyStore{failures: 1 << 30, err: apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")}
	f := newFixture(t, func(s timeseries.Store) timeseries.Store {
		always.Store = s
		return always
	})

	payload, err := EncodeTelemetry(sampleFor(testDevice, 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	if err := f.proc.Handle(ctx, TelemetryTopic(testDevice), payload); err == nil {
		t.Fatal("a message that could not be stored before shutdown must not be acknowledged")
	}
	if len(f.dead.Entries()) != 0 || f.proc.Stats().Rejected != 0 {
		t.Fatal("an outage is not a reason to dead-letter a message")
	}
}

func TestHandleDeadLettersUnexpectedStoreErrors(t *testing.T) {
	broken := &flakyStore{failures: 1 << 30, err: apperr.New(apperr.KindInternal, "boom", "something broke")}
	f := newFixture(t, func(s timeseries.Store) timeseries.Store {
		broken.Store = s
		return broken
	})

	if err := f.send(t, sampleFor(testDevice, 1, 1)); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	entries := f.dead.Entries()
	if len(entries) != 1 || entries[0].Code != "boom" || broken.calls != 1 {
		t.Fatalf("entries = %+v, store calls = %d; an unexpected error is dead-lettered without retrying", entries, broken.calls)
	}
}

type flakyDirectory struct {
	Directory
	failures int
	calls    int
}

func (f *flakyDirectory) Lookup(ctx context.Context, id devices.DeviceID) (DeviceInfo, error) {
	f.calls++
	if f.calls <= f.failures {
		return DeviceInfo{}, apperr.Wrap(apperr.KindUnavailable, "db_down", "database unavailable", errors.New("connection refused"))
	}
	return f.Directory.Lookup(ctx, id)
}

func TestHandleRetriesWhileTheRegistryIsUnavailable(t *testing.T) {
	mem := NewMemoryDirectory()
	mem.Register(testDevice, true)
	flaky := &flakyDirectory{Directory: mem, failures: 4}

	proc, err := NewProcessor(ProcessorConfig{Directory: flaky, Store: timeseries.NewMemoryStore(), DeadLetter: NewMemoryDeadLetter(10), Retry: fastRetry})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := EncodeTelemetry(sampleFor(testDevice, 1, 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := proc.Handle(context.Background(), TelemetryTopic(testDevice), payload); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if flaky.calls != 5 || proc.Stats().Stored != 1 {
		t.Fatalf("registry calls = %d, stats = %+v", flaky.calls, proc.Stats())
	}
}

func TestNewProcessorValidation(t *testing.T) {
	dir, store, dead := NewMemoryDirectory(), timeseries.NewMemoryStore(), NewMemoryDeadLetter(1)
	for name, cfg := range map[string]ProcessorConfig{
		"no directory":   {Store: store, DeadLetter: dead},
		"no store":       {Directory: dir, DeadLetter: dead},
		"no dead letter": {Directory: dir, Store: store},
		"bad retry":      {Directory: dir, Store: store, DeadLetter: dead, Retry: retry.Policy{MaxAttempts: 2}},
	} {
		if _, err := NewProcessor(cfg); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", name, err)
		}
	}
}

func TestMemoryDeadLetterIsBounded(t *testing.T) {
	dead := NewMemoryDeadLetter(1)
	if err := dead.Put(context.Background(), DeadLetterEntry{Code: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := dead.Put(context.Background(), DeadLetterEntry{Code: "b"}); apperr.CodeOf(err) != "dead_letter_full" {
		t.Fatalf("a full store must refuse more entries, got %v", err)
	}
}
