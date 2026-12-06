package simulation

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

// testStart is 06:00 IST, an IST hour boundary, so hourly windows line up with
// the scenario.
var testStart = time.Date(2026, 12, 3, 0, 30, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return testStart.Add(d) }

func station(n int) StationConfig {
	return StationConfig{Device: DeviceIDFor(n), Env: DefaultEnv(), InitialCalibration: 1}
}

func oneStation(cfg StationConfig, duration, interval time.Duration) Scenario {
	return Scenario{
		Name: "test", Seed: 7, Start: testStart, Duration: duration, Interval: interval,
		Stations: []StationConfig{cfg},
	}
}

func mustRun(t *testing.T, sc Scenario) Result {
	t.Helper()
	res, err := Run(sc)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	return res
}

func forDevice(res Result, dev devices.DeviceID) []Delivery {
	var out []Delivery
	for _, d := range res.Deliveries {
		if d.Sample.Key.Device == dev {
			out = append(out, d)
		}
	}
	return out
}

func TestBaselineProducesValidOrderedSimulatedSamples(t *testing.T) {
	res := mustRun(t, Baseline(testStart, 3, time.Hour, time.Minute, 11))

	if len(res.Deliveries) != 180 {
		t.Fatalf("deliveries = %d, want 180", len(res.Deliveries))
	}
	if !slices.IsSortedFunc(res.Deliveries, compareDeliveries) {
		t.Fatal("deliveries must be ordered by arrival time")
	}
	for i := 1; i <= 3; i++ {
		if got := res.Generated[DeviceIDFor(i)]; got != 60 {
			t.Errorf("station %d generated %d samples, want 60", i, got)
		}
	}

	s := Summarize(res)
	if s.Unique != 180 || s.Duplicates != 0 || s.Buffered != 0 || s.OutOfOrder != 0 ||
		s.Unsynced != 0 || s.Faulted != 0 || s.Undelivered != 0 {
		t.Fatalf("unexpected summary: %+v", s)
	}

	for _, d := range res.Deliveries {
		smp := d.Sample
		if err := smp.Validate(); err != nil {
			t.Fatalf("sample %v is invalid: %v", smp.Key, err)
		}
		if !smp.Simulated || !smp.ClockSynced || smp.Key.Boot != 1 || smp.CalibrationVersion != 1 {
			t.Fatalf("unexpected sample flags: %+v", smp)
		}
		if !smp.ReceivedAt.Equal(d.ArrivesAt) {
			t.Fatalf("ReceivedAt %v differs from ArrivesAt %v", smp.ReceivedAt, d.ArrivesAt)
		}
		if len(smp.Values) != 7 {
			t.Fatalf("a healthy sample must carry 7 values, got %d", len(smp.Values))
		}
	}

	seqs := make(map[uint64]bool)
	for _, d := range forDevice(res, DeviceIDFor(1)) {
		seqs[d.Sample.Key.Seq] = true
	}
	for seq := uint64(1); seq <= 60; seq++ {
		if !seqs[seq] {
			t.Fatalf("station 1 has no sample with sequence %d", seq)
		}
	}
}

func TestRunIsDeterministicAndSeedDependent(t *testing.T) {
	first := mustRun(t, Chaos(testStart, 8, time.Hour, time.Minute, 5))
	second := mustRun(t, Chaos(testStart, 8, time.Hour, time.Minute, 5))
	if !reflect.DeepEqual(first, second) {
		t.Fatal("the same scenario and seed must give identical results")
	}

	other := mustRun(t, Chaos(testStart, 8, time.Hour, time.Minute, 6))
	if reflect.DeepEqual(first, other) {
		t.Fatal("a different seed must give different data")
	}
}

func TestOutageIsBufferedAndDrainedInOrder(t *testing.T) {
	cfg := station(1)
	cfg.Offline = []Window{{From: at(10 * time.Minute), To: at(20 * time.Minute)}}
	cfg.Net = Network{Latency: 100 * time.Millisecond, DrainInterval: time.Second}
	res := mustRun(t, oneStation(cfg, time.Hour, time.Minute))

	var buffered []Delivery
	for _, d := range res.Deliveries {
		if d.Buffered {
			buffered = append(buffered, d)
		}
	}
	if len(buffered) != 10 {
		t.Fatalf("buffered deliveries = %d, want 10", len(buffered))
	}

	slices.SortFunc(buffered, func(a, b Delivery) int {
		c, _ := a.Sample.Key.Compare(b.Sample.Key)
		return c
	})
	for i, d := range buffered {
		if want := uint64(11 + i); d.Sample.Key.Seq != want {
			t.Errorf("backlog message %d has sequence %d, want %d", i, d.Sample.Key.Seq, want)
		}
		want := at(20 * time.Minute).Add(time.Duration(i)*time.Second + 100*time.Millisecond)
		if !d.ArrivesAt.Equal(want) {
			t.Errorf("backlog message %d arrives at %v, want %v", i, d.ArrivesAt, want)
		}
	}
	if res.Undelivered != 0 || Summarize(res).Unique != 60 {
		t.Fatalf("every record must arrive exactly once: %+v", Summarize(res))
	}
}

func TestOutageLongerThanTheScenarioLeavesABacklog(t *testing.T) {
	cfg := station(1)
	cfg.Offline = []Window{{From: at(50 * time.Minute), To: at(3 * time.Hour)}}
	res := mustRun(t, oneStation(cfg, time.Hour, time.Minute))

	if res.Generated[cfg.Device] != 60 || res.Undelivered != 10 || len(res.Deliveries) != 50 {
		t.Fatalf("generated=%d undelivered=%d deliveries=%d; want 60, 10, 50",
			res.Generated[cfg.Device], res.Undelivered, len(res.Deliveries))
	}
}

func TestRebootStartsANewBootWithAnUnsyncedClock(t *testing.T) {
	cfg := station(1)
	cfg.Reboots = []time.Time{at(30 * time.Minute)}
	res := mustRun(t, oneStation(cfg, time.Hour, 10*time.Second))

	// 360 slots, minus the two slots (30:00 and 30:10) in which the board is down.
	if res.Generated[cfg.Device] != 358 {
		t.Fatalf("generated = %d, want 358", res.Generated[cfg.Device])
	}

	boot1, boot2, unsynced := 0, 0, 0
	var firstBoot2Seq uint64
	for _, d := range res.Deliveries {
		smp := d.Sample
		switch smp.Key.Boot {
		case 1:
			boot1++
		case 2:
			boot2++
			if firstBoot2Seq == 0 || smp.Key.Seq < firstBoot2Seq {
				firstBoot2Seq = smp.Key.Seq
			}
		default:
			t.Fatalf("unexpected boot counter %d", smp.Key.Boot)
		}
		if !smp.ClockSynced {
			unsynced++
			if smp.DeviceTime.Year() != 1970 {
				t.Errorf("an unsynchronised clock should show a time near 1970, got %v", smp.DeviceTime)
			}
			if err := smp.Validate(); err != nil {
				t.Errorf("an unsynchronised sample must still be valid: %v", err)
			}
		}
	}
	if boot1 != 180 || boot2 != 178 || unsynced != 3 || firstBoot2Seq != 1 {
		t.Fatalf("boot1=%d boot2=%d unsynced=%d firstBoot2Seq=%d; want 180, 178, 3, 1",
			boot1, boot2, unsynced, firstBoot2Seq)
	}
}

func TestDuplicatesAndReorderingAreSimulated(t *testing.T) {
	cfg := station(1)
	cfg.Net = Network{Latency: 50 * time.Millisecond, DuplicateProb: 1, DuplicateDelay: 2 * time.Second, ExtraDelayProb: 0.5, ExtraDelay: 25 * time.Second}
	res := mustRun(t, oneStation(cfg, 20*time.Minute, 10*time.Second))

	s := Summarize(res)
	if s.Deliveries != 240 || s.Unique != 120 || s.Duplicates != 120 {
		t.Fatalf("every record must arrive twice: %+v", s)
	}
	if s.OutOfOrder == 0 {
		t.Fatal("held-back messages must be overtaken by later ones")
	}

	copies := make(map[telemetry.RecordKey]int)
	for _, d := range res.Deliveries {
		copies[d.Sample.Key]++
	}
	for key, n := range copies {
		if n != 2 {
			t.Fatalf("record %v arrived %d times, want 2", key, n)
		}
	}
}

func TestSensorFaultsAreReportedNotGuessed(t *testing.T) {
	cfg := station(1)
	cfg.Faults = []SensorFault{
		{Metric: telemetry.MetricTemperatureC, Window: Window{From: at(10 * time.Minute), To: at(20 * time.Minute)}},
		{Metric: telemetry.MetricSoilMoisturePct, Window: Window{From: at(5 * time.Minute), To: at(6 * time.Minute)}},
	}
	res := mustRun(t, oneStation(cfg, 30*time.Minute, time.Minute))

	for _, d := range res.Deliveries {
		smp := d.Sample
		minute := int(smp.Key.Seq) - 1
		if err := smp.Validate(); err != nil {
			t.Fatalf("a sample with faults must be valid: %v", err)
		}

		switch {
		case minute >= 10 && minute < 20:
			_, hasTemp := smp.Values[telemetry.MetricTemperatureC]
			_, hasDew := smp.Values[telemetry.MetricDewPointC]
			_, hasHumidity := smp.Values[telemetry.MetricHumidityPct]
			if hasTemp || hasDew || !hasHumidity {
				t.Errorf("minute %d: temperature and dew point must be missing, humidity present: %v", minute, smp.Values)
			}
			if !smp.Faulted[telemetry.MetricTemperatureC] || !smp.Faulted[telemetry.MetricDewPointC] || len(smp.Faulted) != 2 {
				t.Errorf("minute %d: unexpected faults %v", minute, smp.Faulted)
			}
		case minute == 5:
			if _, has := smp.Values[telemetry.MetricSoilMoisturePct]; has || len(smp.Faulted) != 1 || !smp.Faulted[telemetry.MetricSoilMoisturePct] {
				t.Errorf("minute 5: only soil moisture should be faulted: %v %v", smp.Values, smp.Faulted)
			}
		default:
			if len(smp.Faulted) != 0 || len(smp.Values) != 7 {
				t.Errorf("minute %d should be healthy: %v %v", minute, smp.Values, smp.Faulted)
			}
		}
	}
	if got := Summarize(res).Faulted; got != 11 {
		t.Fatalf("samples with faults = %d, want 11", got)
	}
}

func TestClockDriftGrowsOverTime(t *testing.T) {
	cfg := station(1)
	cfg.ClockDriftPPM = 1000
	res := mustRun(t, oneStation(cfg, 2*time.Hour, time.Minute))

	var first, last Delivery
	for _, d := range res.Deliveries {
		if d.Sample.Key.Seq == 1 {
			first = d
		}
		if d.Sample.Key.Seq == 120 {
			last = d
		}
	}
	if skew := first.Sample.DeviceTime.Sub(first.Sample.ReceivedAt); skew != 0 {
		t.Errorf("a freshly synchronised clock must show no skew, got %v", skew)
	}
	// 119 minutes at 1000 ppm is 7.14 seconds.
	skew := last.Sample.DeviceTime.Sub(last.Sample.ReceivedAt)
	if skew < 7100*time.Millisecond || skew > 7200*time.Millisecond {
		t.Errorf("skew after 119 minutes = %v, want about 7.14s", skew)
	}
}

func TestAWrongClockIsRejectedByValidation(t *testing.T) {
	cfg := station(1)
	cfg.ClockOffset = 10 * time.Minute
	res := mustRun(t, oneStation(cfg, 10*time.Minute, time.Minute))

	for _, d := range res.Deliveries {
		err := d.Sample.Validate()
		if apperr.CodeOf(err) != "sample_time_in_future" {
			t.Fatalf("a clock that is 10 minutes ahead must be rejected, got %v", err)
		}
	}
}

func TestCalibrationChange(t *testing.T) {
	cfg := station(1)
	cfg.Calibration = []CalibrationChange{{At: at(30 * time.Minute), Version: 2}}
	res := mustRun(t, oneStation(cfg, time.Hour, time.Minute))

	for _, d := range res.Deliveries {
		minute := int(d.Sample.Key.Seq) - 1
		want := uint32(1)
		if minute >= 30 {
			want = 2
		}
		if d.Sample.CalibrationVersion != want {
			t.Fatalf("minute %d has calibration version %d, want %d", minute, d.Sample.CalibrationVersion, want)
		}
	}
}

func TestGatewayOutageAffectsAllItsStations(t *testing.T) {
	cfgs := []StationConfig{station(1), station(2), station(3)}
	for i := range cfgs {
		cfgs[i].Net = Network{DrainInterval: time.Second}
	}
	sc := Scenario{
		Name: "gateway", Seed: 3, Start: testStart, Duration: time.Hour, Interval: time.Minute,
		Stations: cfgs,
		Gateways: []GatewayConfig{{
			ID:      "GW-1",
			Offline: []Window{{From: at(10 * time.Minute), To: at(20 * time.Minute)}},
			Members: []devices.DeviceID{DeviceIDFor(1), DeviceIDFor(2)},
		}},
	}
	res := mustRun(t, sc)

	for n, wantBuffered := range map[int]int{1: 10, 2: 10, 3: 0} {
		buffered := 0
		for _, d := range forDevice(res, DeviceIDFor(n)) {
			if d.Buffered {
				buffered++
			}
			wantGateway := ""
			if n != 3 {
				wantGateway = "GW-1"
			}
			if d.Gateway != wantGateway {
				t.Fatalf("station %d: gateway = %q, want %q", n, d.Gateway, wantGateway)
			}
		}
		if buffered != wantBuffered {
			t.Errorf("station %d: buffered = %d, want %d", n, buffered, wantBuffered)
		}
	}
	if res.Undelivered != 0 {
		t.Fatalf("the gateway comes back, so nothing stays undelivered, got %d", res.Undelivered)
	}
}

func TestEndToEndThroughTheBackendPipeline(t *testing.T) {
	cfg := station(1)
	cfg.Offline = []Window{{From: at(40 * time.Minute), To: at(50 * time.Minute)}}
	cfg.Reboots = []time.Time{at(30 * time.Minute)}
	cfg.Net = Network{Latency: 100 * time.Millisecond, Jitter: time.Second, DuplicateProb: 0.3, DuplicateDelay: 5 * time.Second, ExtraDelayProb: 0.2, ExtraDelay: 90 * time.Second, DrainInterval: 200 * time.Millisecond}
	dev := cfg.Device

	res := mustRun(t, oneStation(cfg, 2*time.Hour, time.Minute))

	// 120 slots, minus the one (at 30:00) in which the board is down.
	if res.Generated[dev] != 119 || res.Undelivered != 0 {
		t.Fatalf("generated=%d undelivered=%d; want 119, 0", res.Generated[dev], res.Undelivered)
	}
	s := Summarize(res)
	if s.Duplicates == 0 || s.OutOfOrder == 0 {
		t.Fatalf("the scenario must exercise duplicates and reordering: %+v", s)
	}
	backlog := 0
	for _, d := range res.Deliveries {
		if d.Buffered && !d.Duplicate {
			backlog++
		}
	}
	if backlog != 10 {
		t.Fatalf("records from the backlog = %d, want 10", backlog)
	}

	ctx := context.Background()
	store := timeseries.NewMemoryStore()
	latest := telemetry.NewLatestStore()
	for _, d := range res.Deliveries {
		if _, err := store.InsertSample(ctx, d.Sample); err != nil {
			t.Fatalf("InsertSample(%v) error = %v", d.Sample.Key, err)
		}
		if _, err := latest.Apply(d.Sample); err != nil {
			t.Fatalf("Apply(%v) error = %v", d.Sample.Key, err)
		}
	}

	stored, truncated, err := store.SyncedSamples(ctx, dev, testStart, at(3*time.Hour), 1000)
	if err != nil || truncated || len(stored) != 119 {
		t.Fatalf("stored %d samples (truncated=%v, err=%v); duplicates must be dropped and nothing lost: want 119", len(stored), truncated, err)
	}

	got, ok := latest.Get(dev)
	want := telemetry.RecordKey{Device: dev, Boot: 2, Seq: 89}
	if !ok || got.Key != want {
		t.Fatalf("live state = %v (found=%v), want %v whatever the arrival order", got.Key, ok, want)
	}

	agg, err := timeseries.NewAggregator(store, clock.NewFake(at(4*time.Hour)), time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	hour1, err := agg.AggregateHour(ctx, dev, at(0))
	if err != nil {
		t.Fatalf("AggregateHour(first) error = %v", err)
	}
	hour2, err := agg.AggregateHour(ctx, dev, at(time.Hour))
	if err != nil {
		t.Fatalf("AggregateHour(second) error = %v", err)
	}

	if hour1.SampleCount != 59 || hour1.ExpectedCount != 60 || hour1.Partial || !hour1.Simulated {
		t.Errorf("first hour: %+v", hour1)
	}
	if hour1.Metrics[telemetry.MetricTemperatureC].Count != 59 {
		t.Errorf("first hour temperature count = %d, want 59", hour1.Metrics[telemetry.MetricTemperatureC].Count)
	}
	if hour2.SampleCount != 60 || hour2.Partial {
		t.Errorf("second hour: %+v", hour2)
	}
}
