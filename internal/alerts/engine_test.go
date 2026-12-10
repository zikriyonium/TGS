package alerts

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var bg = context.Background()

var engNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

const engDevice devices.DeviceID = "ESP32-S3-ENG-000001"

type fixture struct {
	eng   *Engine
	store *MemoryStore
	repo  *stations.MemoryRepository
	clk   *clock.Fake
	st    stations.StationID
}

func newFixture(t *testing.T, wrap func(Store) Store) *fixture {
	t.Helper()
	repo := stations.NewMemoryRepository()
	st, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = repo.Create(bg, stations.Station{
		ID: st, Code: "TANZILENG01", Name: "Eng One", Village: "Village", District: "Ballia",
		State: "Uttar Pradesh", CreatedAt: engNow.Add(-48 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.BindDevice(bg, stations.Binding{StationID: st, DeviceID: engDevice, From: engNow.Add(-24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}

	store := NewMemoryStore()
	var used Store = store
	if wrap != nil {
		used = wrap(store)
	}
	clk := clock.NewFake(engNow)
	eng, err := NewEngine(Config{Store: used, Stations: repo, Clock: clk})
	if err != nil {
		t.Fatalf("NewEngine() error = %v", err)
	}
	return &fixture{eng: eng, store: store, repo: repo, clk: clk, st: st}
}

func (f *fixture) sample(seq uint64, values map[telemetry.Metric]float64) telemetry.Sample {
	now := f.clk.Now()
	return telemetry.Sample{
		Key:         telemetry.RecordKey{Device: engDevice, Boot: 1, Seq: seq},
		DeviceTime:  now,
		ReceivedAt:  now,
		ClockSynced: true,
		Values:      values,
	}
}

func (f *fixture) eval(t *testing.T, s telemetry.Sample) Result {
	t.Helper()
	res, err := f.eng.Evaluate(bg, []telemetry.Sample{s})
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	return res
}

func (f *fixture) open(t *testing.T, metric telemetry.Metric, dir Direction) Alert {
	t.Helper()
	a, found, err := f.store.FindOpen(bg, f.st, metric, dir)
	if err != nil || !found {
		t.Fatalf("no open %s alert for %s (found=%v, err=%v)", dir, metric, found, err)
	}
	return a
}

func (f *fixture) all(t *testing.T) []Alert {
	t.Helper()
	list, err := f.store.List(bg, f.st, false, 100, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func battery(v float64) map[telemetry.Metric]float64 {
	return map[telemetry.Metric]float64{telemetry.MetricBatteryV: v}
}

func TestBatteryAlertLifecycle(t *testing.T) {
	f := newFixture(t, nil)
	seq := uint64(0)
	step := func(v float64) Result {
		f.clk.Advance(30 * time.Second)
		seq++
		return f.eval(t, f.sample(seq, battery(v)))
	}

	if res := step(3.9); res != (Result{Samples: 1}) {
		t.Fatalf("healthy battery: %+v", res)
	}

	if res := step(3.5); res != (Result{Samples: 1, Raised: 1}) {
		t.Fatalf("below the warning limit: %+v", res)
	}
	a := f.open(t, telemetry.MetricBatteryV, Below)
	if a.Severity != SeverityWarning || a.Limit != 3.6 || a.Value != 3.5 || a.Device != engDevice {
		t.Fatalf("raised alert = %+v", a)
	}

	if res := step(3.5); res != (Result{Samples: 1}) {
		t.Fatalf("the same reading again must change nothing: %+v", res)
	}

	if res := step(3.3); res != (Result{Samples: 1, Escalated: 1}) {
		t.Fatalf("below the critical limit: %+v", res)
	}
	if a := f.open(t, telemetry.MetricBatteryV, Below); a.Severity != SeverityCritical || a.Limit != 3.4 {
		t.Fatalf("escalated alert = %+v", a)
	}

	if res := step(3.2); res != (Result{Samples: 1, Updated: 1}) {
		t.Fatalf("a lower value only updates: %+v", res)
	}

	if res := step(3.5); res != (Result{Samples: 1, Deescalated: 1}) {
		t.Fatalf("recovering from critical to warning: %+v", res)
	}
	if a := f.open(t, telemetry.MetricBatteryV, Below); a.Severity != SeverityWarning || a.Limit != 3.6 {
		t.Fatalf("de-escalated alert = %+v", a)
	}

	if res := step(3.62); res != (Result{Samples: 1, Updated: 1}) {
		t.Fatalf("inside the hysteresis band the alert stays open: %+v", res)
	}

	if res := step(3.7); res != (Result{Samples: 1, Cleared: 1}) {
		t.Fatalf("beyond the band the alert clears: %+v", res)
	}
	if _, found, _ := f.store.FindOpen(bg, f.st, telemetry.MetricBatteryV, Below); found {
		t.Fatal("no alert may be open after it cleared")
	}

	var kinds []string
	for _, e := range f.store.Events() {
		kinds = append(kinds, e.Kind)
	}
	want := []string{EventRaised, EventEscalated, EventDeescalated, EventCleared}
	if len(kinds) != len(want) {
		t.Fatalf("events = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events = %v, want %v", kinds, want)
		}
	}

	first := f.all(t)[0]
	if res := step(3.5); res != (Result{Samples: 1, Raised: 1}) {
		t.Fatalf("a new violation after clearing: %+v", res)
	}
	if second := f.open(t, telemetry.MetricBatteryV, Below); second.ID == first.ID {
		t.Fatal("a new violation must create a new alert and keep the old one as history")
	}
	if got := len(f.all(t)); got != 2 {
		t.Fatalf("alerts = %d, want 2", got)
	}
}

func TestTemperatureInBothDirections(t *testing.T) {
	f := newFixture(t, nil)
	seq := uint64(0)
	temp := func(v float64) Result {
		f.clk.Advance(30 * time.Second)
		seq++
		return f.eval(t, f.sample(seq, map[telemetry.Metric]float64{telemetry.MetricTemperatureC: v}))
	}

	if res := temp(2); res.Raised != 1 {
		t.Fatalf("2 degrees: %+v", res)
	}
	if a := f.open(t, telemetry.MetricTemperatureC, Below); a.Severity != SeverityWarning || a.Limit != 4 {
		t.Fatalf("frost warning = %+v", a)
	}
	if res := temp(-1); res.Escalated != 1 {
		t.Fatalf("-1 degree: %+v", res)
	}
	if a := f.open(t, telemetry.MetricTemperatureC, Below); a.Severity != SeverityCritical || a.Limit != 0 {
		t.Fatalf("frost critical = %+v", a)
	}
	if res := temp(10); res.Cleared != 1 {
		t.Fatalf("10 degrees: %+v", res)
	}

	if res := temp(41); res.Raised != 1 {
		t.Fatalf("41 degrees: %+v", res)
	}
	if a := f.open(t, telemetry.MetricTemperatureC, Above); a.Severity != SeverityWarning || a.Limit != 40 {
		t.Fatalf("heat warning = %+v", a)
	}
	if res := temp(46); res.Escalated != 1 {
		t.Fatalf("46 degrees: %+v", res)
	}
	if res := temp(20); res.Cleared != 1 {
		t.Fatalf("20 degrees: %+v", res)
	}

	if got := len(f.all(t)); got != 2 {
		t.Fatalf("alerts = %d, want one frost and one heat alert", got)
	}
}

func TestReadingsThatSayNothingAreIgnored(t *testing.T) {
	f := newFixture(t, nil)

	faulted := f.sample(1, battery(3.0))
	faulted.Faulted = map[telemetry.Metric]bool{telemetry.MetricBatteryV: true}
	if res := f.eval(t, faulted); res.Raised != 0 || res.Skipped != 0 {
		t.Fatalf("a faulted sensor: %+v", res)
	}

	if res := f.eval(t, f.sample(2, map[telemetry.Metric]float64{telemetry.MetricHumidityPct: 10})); res.Raised != 0 {
		t.Fatalf("a metric without a rule: %+v", res)
	}
	if res := f.eval(t, f.sample(3, battery(math.NaN()))); res.Raised != 0 {
		t.Fatalf("a value that is not a number: %+v", res)
	}

	stale := f.sample(4, battery(3.0))
	stale.ReceivedAt = engNow.Add(-10 * time.Minute)
	if res := f.eval(t, stale); res.Raised != 0 || res.Skipped != 1 {
		t.Fatalf("a reading older than 5 minutes: %+v", res)
	}

	unbound := f.sample(5, battery(3.0))
	unbound.Key.Device = "ESP32-S3-ENG-000099"
	if res := f.eval(t, unbound); res.Raised != 0 || res.Skipped != 1 {
		t.Fatalf("a device without a station: %+v", res)
	}

	if got := len(f.all(t)); got != 0 {
		t.Fatalf("no alert may exist, got %d", got)
	}
}

func TestSimulatedFlagIsCarriedToTheAlert(t *testing.T) {
	f := newFixture(t, nil)

	s := f.sample(1, battery(3.5))
	s.Simulated = true
	f.eval(t, s)

	if a := f.open(t, telemetry.MetricBatteryV, Below); !a.Simulated {
		t.Fatalf("alert = %+v; a simulated reading must give a simulated alert", a)
	}
	events := f.store.Events()
	if len(events) != 1 || !events[0].Simulated {
		t.Fatalf("events = %+v; the event must be marked simulated so no notification is sent", events)
	}
}

func TestSeveralAlertsOfOneReadingHaveDistinctTimes(t *testing.T) {
	f := newFixture(t, nil)
	res := f.eval(t, f.sample(1, map[telemetry.Metric]float64{
		telemetry.MetricBatteryV:       3.5,
		telemetry.MetricTemperatureC:   2,
		telemetry.MetricSoilMoisturePct: 10,
	}))
	if res.Raised != 3 {
		t.Fatalf("result = %+v, want 3 alerts", res)
	}

	list := f.all(t)
	if len(list) != 3 {
		t.Fatalf("alerts = %d", len(list))
	}
	for i := 1; i < len(list); i++ {
		if !list[i-1].RaisedAt.After(list[i].RaisedAt) {
			t.Fatalf("raised times must be strictly decreasing newest first: %v then %v", list[i-1].RaisedAt, list[i].RaisedAt)
		}
	}
}

func TestEachStationHasItsOwnAlerts(t *testing.T) {
	f := newFixture(t, nil)

	otherStation, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = f.repo.Create(bg, stations.Station{
		ID: otherStation, Code: "TANZILENG02", Name: "Eng Two", Village: "Village", District: "Mau",
		State: "Uttar Pradesh", CreatedAt: engNow.Add(-48 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	const otherDevice devices.DeviceID = "ESP32-S3-ENG-000002"
	if err := f.repo.BindDevice(bg, stations.Binding{StationID: otherStation, DeviceID: otherDevice, From: engNow.Add(-24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}

	healthy := f.sample(1, battery(3.9))
	healthy.Key.Device = otherDevice
	res, err := f.eng.Evaluate(bg, []telemetry.Sample{f.sample(1, battery(3.5)), healthy})
	if err != nil || res.Raised != 1 {
		t.Fatalf("Evaluate() = %+v, %v", res, err)
	}
	if got, _ := f.store.List(bg, otherStation, false, 10, time.Time{}); len(got) != 0 {
		t.Fatalf("the healthy station must have no alert: %+v", got)
	}
	if got := len(f.all(t)); got != 1 {
		t.Fatalf("the first station must have one alert, got %d", got)
	}
}

type failingFind struct {
	Store
	metric telemetry.Metric
}

func (f failingFind) FindOpen(ctx context.Context, st stations.StationID, m telemetry.Metric, d Direction) (Alert, bool, error) {
	if m == f.metric {
		return Alert{}, false, apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")
	}
	return f.Store.FindOpen(ctx, st, m, d)
}

func TestAFailingEvaluationDoesNotStopTheOthers(t *testing.T) {
	f := newFixture(t, func(s Store) Store { return failingFind{Store: s, metric: telemetry.MetricBatteryV} })

	res, err := f.eng.Evaluate(bg, []telemetry.Sample{f.sample(1, map[telemetry.Metric]float64{
		telemetry.MetricBatteryV:     3.5,
		telemetry.MetricTemperatureC: 2,
	})})
	if apperr.CodeOf(err) != "alerts_incomplete" || apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("err = %v, want unavailable/alerts_incomplete", err)
	}
	if res.Failures != 1 || res.Raised != 1 {
		t.Fatalf("result = %+v; the temperature alert must still be raised", res)
	}
	if _, found, _ := f.store.FindOpen(bg, f.st, telemetry.MetricTemperatureC, Below); !found {
		t.Fatal("the temperature alert must exist")
	}
}

func TestEvaluateStopsWhenTheContextEnds(t *testing.T) {
	f := newFixture(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := f.eng.Evaluate(ctx, []telemetry.Sample{f.sample(1, battery(3.5))}); err == nil {
		t.Fatal("a cancelled context must stop the evaluation")
	}
	if got := len(f.all(t)); got != 0 {
		t.Fatalf("alerts = %d, want none", got)
	}
}

type fakeSource struct {
	samples []telemetry.Sample
	since   time.Time
	err     error
}

func (f *fakeSource) LatestSamplesSince(_ context.Context, since time.Time) ([]telemetry.Sample, error) {
	f.since = since
	return f.samples, f.err
}

func TestRunReadsTheNewestReadings(t *testing.T) {
	f := newFixture(t, nil)
	src := &fakeSource{samples: []telemetry.Sample{f.sample(1, battery(3.5))}}

	if err := f.eng.Run(bg, src); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if want := engNow.Add(-DefaultMaxSampleAge); !src.since.Equal(want) {
		t.Fatalf("readings requested since %v, want %v", src.since, want)
	}
	f.open(t, telemetry.MetricBatteryV, Below)

	failing := &fakeSource{err: apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")}
	if err := f.eng.Run(bg, failing); apperr.CodeOf(err) != "db_down" {
		t.Fatalf("a source error must be returned: %v", err)
	}

	job := Job(f.eng, src, 30*time.Second)
	if job.Name != "alerts" || job.Every != 30*time.Second || job.Run == nil {
		t.Fatalf("Job() = %+v", job)
	}
}

func TestNewEngineValidation(t *testing.T) {
	repo := stations.NewMemoryRepository()
	store := NewMemoryStore()

	if _, err := NewEngine(Config{Stations: repo}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no store: %v", err)
	}
	if _, err := NewEngine(Config{Store: store}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no station lookup: %v", err)
	}
	if _, err := NewEngine(Config{Store: store, Stations: repo, MaxSampleAge: -time.Second}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("negative age: %v", err)
	}
	bad := []Rule{{Metric: "wind_kmh", Direction: Below, Levels: []Level{{Severity: SeverityWarning, Limit: 1}}}}
	if _, err := NewEngine(Config{Store: store, Stations: repo, Rules: bad}); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Errorf("invalid rules: %v", err)
	}
	if _, err := NewEngine(Config{Store: store, Stations: repo}); err != nil {
		t.Errorf("a valid configuration was rejected: %v", err)
	}
}
