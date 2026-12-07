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

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

var bg = context.Background()

// Regular tests use January 2030; the purge test uses December 2029 so that
// dropping its partitions cannot affect the others.
var jan10 = time.Date(2030, 1, 10, 6, 0, 0, 0, time.UTC)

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

func newStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	pool := testPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsurePartitions(bg, jan10, 5); err != nil {
		t.Fatalf("EnsurePartitions() error = %v", err)
	}
	return store, pool
}

func newDevice(t *testing.T, pool *pgxpool.Pool) devices.DeviceID {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	id := devices.DeviceID("ESP32-S3-PG-" + strings.ToUpper(hex.EncodeToString(b)))
	if _, err := pool.Exec(bg, `INSERT INTO devices (device_id) VALUES ($1)`, string(id)); err != nil {
		t.Fatalf("registering a device: %v", err)
	}
	return id
}

func mkSample(dev devices.DeviceID, boot uint32, seq uint64, at time.Time, temp float64) telemetry.Sample {
	return telemetry.Sample{
		Key:         telemetry.RecordKey{Device: dev, Boot: boot, Seq: seq},
		DeviceTime:  at,
		ReceivedAt:  at.Add(time.Second),
		ClockSynced: true,
		Values:      map[telemetry.Metric]float64{telemetry.MetricTemperatureC: temp},
	}
}

func TestEnsurePartitionsIsIdempotent(t *testing.T) {
	store, _ := newStore(t)
	created, err := store.EnsurePartitions(bg, jan10, 5)
	if err != nil || created != 0 {
		t.Fatalf("second EnsurePartitions() = %d, %v; want 0, nil", created, err)
	}
	if _, err := store.EnsurePartitions(bg, jan10, 0); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("zero days error = %v, want invalid", err)
	}
}

func TestInsertDeduplicatesAcrossDays(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)

	first := mkSample(dev, 1, 1, jan10, 20)
	if ok, err := store.InsertSample(bg, first); err != nil || !ok {
		t.Fatalf("first insert = %v, %v", ok, err)
	}
	again := mkSample(dev, 1, 1, jan10, 45)
	again.ReceivedAt = first.ReceivedAt.Add(24 * time.Hour)
	if ok, err := store.InsertSample(bg, again); err != nil || ok {
		t.Fatalf("redelivery on another day = %v, %v; want false, nil", ok, err)
	}

	got, truncated, err := store.SyncedSamples(bg, dev, jan10.Add(-time.Hour), jan10.Add(time.Hour), 10)
	if err != nil || truncated || len(got) != 1 || got[0].Values[telemetry.MetricTemperatureC] != 20 {
		t.Fatalf("SyncedSamples() = %v, %v, %v", got, truncated, err)
	}
}

func TestSampleRoundTrip(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)

	in := mkSample(dev, 3, 42, jan10, 27.5)
	in.CalibrationVersion = 2
	in.Simulated = true
	in.Values[telemetry.MetricHumidityPct] = 68
	in.Values[telemetry.MetricBatteryV] = 3.5
	in.Faulted = map[telemetry.Metric]bool{telemetry.MetricSoilMoisturePct: true}
	if ok, err := store.InsertSample(bg, in); err != nil || !ok {
		t.Fatalf("InsertSample() = %v, %v", ok, err)
	}

	got, _, err := store.SyncedSamples(bg, dev, jan10.Add(-time.Hour), jan10.Add(time.Hour), 10)
	if err != nil || len(got) != 1 {
		t.Fatalf("SyncedSamples() = %v, %v", got, err)
	}
	out := got[0]
	if out.Key != in.Key || out.CalibrationVersion != 2 || !out.Simulated || !out.ClockSynced {
		t.Fatalf("unexpected sample: %+v", out)
	}
	if !out.DeviceTime.Equal(in.DeviceTime) || !out.ReceivedAt.Equal(in.ReceivedAt) {
		t.Fatalf("timestamps differ: %v %v", out.DeviceTime, out.ReceivedAt)
	}
	if len(out.Values) != 3 || out.Values[telemetry.MetricTemperatureC] != 27.5 ||
		out.Values[telemetry.MetricHumidityPct] != 68 || out.Values[telemetry.MetricBatteryV] != 3.5 {
		t.Fatalf("unexpected values: %v", out.Values)
	}
	if len(out.Faulted) != 1 || !out.Faulted[telemetry.MetricSoilMoisturePct] {
		t.Fatalf("unexpected faults: %v", out.Faulted)
	}
}

func TestSyncedSamplesFilterOrderAndLimit(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)
	other := newDevice(t, pool)

	insert := func(s telemetry.Sample) {
		t.Helper()
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	end := jan10.Add(time.Hour)
	insert(mkSample(dev, 1, 3, jan10.Add(30*time.Minute), 30))
	insert(mkSample(dev, 1, 1, jan10, 10))
	insert(mkSample(dev, 1, 2, jan10.Add(15*time.Minute), 20))
	insert(mkSample(dev, 1, 4, end, 45))
	insert(mkSample(dev, 1, 5, jan10.Add(-time.Second), 45))
	insert(mkSample(other, 1, 1, jan10.Add(time.Minute), 45))
	unsynced := mkSample(dev, 1, 6, jan10.Add(time.Minute), 45)
	unsynced.ClockSynced = false
	insert(unsynced)

	got, truncated, err := store.SyncedSamples(bg, dev, jan10, end, 10)
	if err != nil || truncated || len(got) != 3 {
		t.Fatalf("SyncedSamples() len=%d truncated=%v err=%v; want 3 samples", len(got), truncated, err)
	}
	for i, want := range []uint64{1, 2, 3} {
		if got[i].Key.Seq != want {
			t.Errorf("sample %d has sequence %d, want %d", i, got[i].Key.Seq, want)
		}
	}

	limited, truncated, err := store.SyncedSamples(bg, dev, jan10, end, 2)
	if err != nil || !truncated || len(limited) != 2 {
		t.Fatalf("limit 2: len=%d truncated=%v err=%v", len(limited), truncated, err)
	}

	if _, _, err := store.SyncedSamples(bg, dev, jan10, end, 0); apperr.CodeOf(err) != "limit_invalid" {
		t.Errorf("zero limit error = %v", err)
	}
	if _, _, err := store.SyncedSamples(bg, dev, jan10, jan10, 5); apperr.CodeOf(err) != "time_range_invalid" {
		t.Errorf("empty range error = %v", err)
	}
	if _, _, err := store.SyncedSamples(bg, "bad", jan10, end, 5); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("invalid device error = %v", err)
	}
}

func TestInsertErrors(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)

	unknown := mkSample("ESP32-S3-PG-NOTREGISTERED", 1, 1, jan10, 20)
	if _, err := store.InsertSample(bg, unknown); apperr.CodeOf(err) != "device_not_registered" {
		t.Errorf("unregistered device error = %v", err)
	}

	noPartition := mkSample(dev, 1, 1, time.Date(2031, 6, 1, 0, 0, 0, 0, time.UTC), 20)
	_, err := store.InsertSample(bg, noPartition)
	if apperr.KindOf(err) != apperr.KindUnavailable || apperr.CodeOf(err) != "database_partition_missing" {
		t.Errorf("missing partition: kind=%v code=%q err=%v", apperr.KindOf(err), apperr.CodeOf(err), err)
	}

	invalid := mkSample(dev, 1, 2, jan10, 500)
	if _, err := store.InsertSample(bg, invalid); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("out-of-range value error = %v", err)
	}
}

func TestAggregateRoundTripAndOverwrite(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)

	start, end := timeseries.HourWindow(jan10)
	samples := []telemetry.Sample{
		mkSample(dev, 1, 1, start, 10),
		mkSample(dev, 1, 2, start.Add(15*time.Minute), 20),
	}
	samples[1].Values[telemetry.MetricRainMM] = 1.5
	agg, err := telemetry.AggregateWindow(dev, start, end, telemetry.Options{ExpectedInterval: 15 * time.Minute}, samples)
	if err != nil {
		t.Fatal(err)
	}

	if err := store.PutAggregate(bg, timeseries.GranularityHour, agg); err != nil {
		t.Fatalf("PutAggregate() error = %v", err)
	}
	got, err := store.Aggregates(bg, dev, timeseries.GranularityHour, start, end)
	if err != nil || len(got) != 1 {
		t.Fatalf("Aggregates() = %v, %v", got, err)
	}
	a := got[0]
	if a.SampleCount != 2 || a.ExpectedCount != 4 || !a.Partial || a.Completeness != 0.5 || a.RainTotalMM != 1.5 {
		t.Fatalf("unexpected aggregate: %+v", a)
	}
	temp := a.Metrics[telemetry.MetricTemperatureC]
	if temp.Count != 2 || temp.Min != 10 || temp.Max != 20 || temp.Mean != 15 {
		t.Fatalf("unexpected temperature stats: %+v", temp)
	}
	if len(a.CalibrationVersions) != 1 || a.CalibrationVersions[0] != 0 {
		t.Fatalf("unexpected calibration versions: %v", a.CalibrationVersions)
	}

	agg.SampleCount = 4
	agg.Completeness = 1
	agg.Partial = false
	if err := store.PutAggregate(bg, timeseries.GranularityHour, agg); err != nil {
		t.Fatal(err)
	}
	got, _ = store.Aggregates(bg, dev, timeseries.GranularityHour, start, end)
	if len(got) != 1 || got[0].SampleCount != 4 || got[0].Partial {
		t.Fatalf("a recomputed aggregate must replace the old one: %+v", got)
	}

	if none, _ := store.Aggregates(bg, dev, timeseries.GranularityHour, end, end.Add(time.Hour)); len(none) != 0 {
		t.Fatalf("an aggregate outside the range must not be returned: %v", none)
	}
	if none, _ := store.Aggregates(bg, dev, timeseries.GranularityDay, start, end); len(none) != 0 {
		t.Fatalf("aggregates of another granularity must not be returned: %v", none)
	}
}

func TestAggregateErrors(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)
	start, end := timeseries.HourWindow(jan10)
	agg, err := telemetry.AggregateWindow(dev, start, end, telemetry.Options{ExpectedInterval: 15 * time.Minute}, nil)
	if err != nil {
		t.Fatal(err)
	}

	misaligned := agg
	misaligned.Start = misaligned.Start.Add(30 * time.Minute)
	if err := store.PutAggregate(bg, timeseries.GranularityHour, misaligned); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("misaligned aggregate error = %v", err)
	}

	unknown := agg
	unknown.Device = "ESP32-S3-PG-NOTREGISTERED"
	if err := store.PutAggregate(bg, timeseries.GranularityHour, unknown); apperr.CodeOf(err) != "device_not_registered" {
		t.Errorf("unregistered device error = %v", err)
	}
	if _, err := store.Aggregates(bg, dev, timeseries.Granularity("week"), start, end); apperr.CodeOf(err) != "granularity_invalid" {
		t.Errorf("unknown granularity error = %v", err)
	}
}

func TestRetentionDropsOldPartitions(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)

	if _, err := pool.Exec(bg, "DELETE FROM telemetry_samples WHERE device_time < '2029-12-12'"); err != nil {
		t.Fatal(err)
	}
	dec10 := time.Date(2029, 12, 10, 5, 0, 0, 0, time.UTC)
	if created, err := store.EnsurePartitions(bg, dec10, 5); err != nil {
		t.Fatalf("EnsurePartitions() = %d, %v", created, err)
	}
	for _, s := range []telemetry.Sample{
		mkSample(dev, 1, 1, dec10, 10),
		mkSample(dev, 1, 2, dec10.AddDate(0, 0, 4), 20),
	} {
		if ok, err := store.InsertSample(bg, s); err != nil || !ok {
			t.Fatalf("InsertSample() = %v, %v", ok, err)
		}
	}

	cutoff := time.Date(2029, 12, 12, 0, 0, 0, 0, time.UTC)
	deleted, err := store.PurgeSamplesBefore(bg, cutoff)
	if err != nil || deleted != 1 {
		t.Fatalf("PurgeSamplesBefore() = %d, %v; want 1, nil", deleted, err)
	}

	left, _, err := store.SyncedSamples(bg, dev, dec10.Add(-time.Hour), dec10.AddDate(0, 0, 5), 10)
	if err != nil || len(left) != 1 || left[0].Key.Seq != 2 {
		t.Fatalf("wrong samples left after the purge: %v, %v", left, err)
	}

	if again, err := store.PurgeSamplesBefore(bg, cutoff); err != nil || again != 0 {
		t.Fatalf("purging twice = %d, %v; want 0, nil", again, err)
	}
	if dropped, err := store.DropPartitionsBefore(bg, cutoff); err != nil || dropped != 0 {
		t.Fatalf("DropPartitionsBefore() after the purge = %d, %v; want 0, nil", dropped, err)
	}
}

func TestStoreWorksWithTheAggregator(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)

	start, _ := timeseries.HourWindow(jan10)
	for i := 0; i < 4; i++ {
		s := mkSample(dev, 1, uint64(i+1), start.Add(time.Duration(i)*15*time.Minute), float64(10*(i+1)))
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}

	agg, err := timeseries.NewAggregator(store, nil, 15*time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := agg.AggregateHour(bg, dev, start)
	if err != nil {
		t.Fatalf("AggregateHour() error = %v", err)
	}
	if got.SampleCount != 4 || got.Metrics[telemetry.MetricTemperatureC].Mean != 25 {
		t.Fatalf("unexpected aggregate: %+v", got)
	}

	stored, err := store.Aggregates(bg, dev, timeseries.GranularityHour, got.Start, got.End)
	if err != nil || len(stored) != 1 || stored[0].SampleCount != 4 {
		t.Fatalf("the aggregate must be stored: %v, %v", stored, err)
	}
}
