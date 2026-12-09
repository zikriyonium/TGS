package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

// jobStart is 06:00 IST, an IST hour boundary.
var jobStart = time.Date(2026, 12, 3, 0, 30, 0, 0, time.UTC)

const jobDevice devices.DeviceID = "ESP32-S3-JOBS-000001"

const jobOther devices.DeviceID = "ESP32-S3-JOBS-000002"

var bg = context.Background()

type aggFixture struct {
	store *timeseries.MemoryStore
	state *MemoryState
	clk   *clock.Fake
	job   *AggregationJob
}

func newAggFixture(t *testing.T, now time.Time, wrap func(*timeseries.MemoryStore) timeseries.Store) *aggFixture {
	t.Helper()
	f := &aggFixture{store: timeseries.NewMemoryStore(), state: NewMemoryState(), clk: clock.NewFake(now)}
	f.job = f.jobOver(t, wrap)
	return f
}

func (f *aggFixture) jobOver(t *testing.T, wrap func(*timeseries.MemoryStore) timeseries.Store) *AggregationJob {
	t.Helper()
	var store timeseries.Store = f.store
	if wrap != nil {
		store = wrap(f.store)
	}
	agg, err := timeseries.NewAggregator(store, f.clk, 15*time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	job, err := NewAggregationJob(AggregationConfig{Index: f.store, Aggregator: agg, State: f.state, Clock: f.clk})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// add stores a synchronised sample of dev at device time at, received at the
// given time.
func (f *aggFixture) add(t *testing.T, dev devices.DeviceID, seq uint64, at, received time.Time) {
	t.Helper()
	var s telemetry.Sample
	s.Key = telemetry.RecordKey{Device: dev, Boot: 1, Seq: seq}
	s.DeviceTime = at
	s.ReceivedAt = received
	s.ClockSynced = true
	s.Values = map[telemetry.Metric]float64{telemetry.MetricTemperatureC: 20 + float64(seq%5)}
	if _, err := f.store.InsertSample(bg, s); err != nil {
		t.Fatal(err)
	}
}

func (f *aggFixture) hours(t *testing.T, dev devices.DeviceID, from, to time.Time) []telemetry.Aggregate {
	t.Helper()
	out, err := f.store.Aggregates(bg, dev, timeseries.GranularityHour, from, to)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *aggFixture) days(t *testing.T, dev devices.DeviceID) []telemetry.Aggregate {
	t.Helper()
	dayStart, dayEnd := timeseries.DayWindow(jobStart)
	out, err := f.store.Aggregates(bg, dev, timeseries.GranularityDay, dayStart, dayEnd)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *aggFixture) run(t *testing.T) AggregationResult {
	t.Helper()
	if err := f.job.Run(bg); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	return f.job.Last()
}

func TestAggregationFollowsNewLateAndClosingData(t *testing.T) {
	f := newAggFixture(t, jobStart.Add(70*time.Minute), nil) // 01:40
	for i, at := range []time.Duration{0, 15 * time.Minute, 30 * time.Minute, 45 * time.Minute, 60 * time.Minute} {
		f.add(t, jobDevice, uint64(i+1), jobStart.Add(at), jobStart.Add(at+time.Second))
	}

	// First run: the first hour is complete and closed, the second has one sample and is open.
	if res := f.run(t); res.Windows != 2 || res.Days != 1 || res.Failures != 0 {
		t.Fatalf("first run = %+v, want 2 windows and 1 day", res)
	}
	hours := f.hours(t, jobDevice, jobStart, jobStart.Add(3*time.Hour))
	if len(hours) != 2 || hours[0].SampleCount != 4 || hours[0].Partial || hours[1].SampleCount != 1 || !hours[1].Partial {
		t.Fatalf("hours after the first run = %+v", hours)
	}
	if days := f.days(t, jobDevice); len(days) != 1 || days[0].SampleCount != 5 {
		t.Fatalf("day after the first run = %+v", days)
	}

	// Nothing new and no hour has ended: nothing to do.
	if res := f.run(t); res.Windows != 0 || res.Days != 0 {
		t.Fatalf("a run without news = %+v, want no work", res)
	}

	// Late samples of the second hour arrive after that hour has ended.
	f.clk.Set(jobStart.Add(125 * time.Minute)) // 02:35
	for i, at := range []time.Duration{75 * time.Minute, 90 * time.Minute, 105 * time.Minute} {
		f.add(t, jobDevice, uint64(i+6), jobStart.Add(at), jobStart.Add(110*time.Minute))
	}
	if res := f.run(t); res.Windows != 1 || res.Days != 1 {
		t.Fatalf("run with late data = %+v, want 1 window and 1 day", res)
	}
	hours = f.hours(t, jobDevice, jobStart, jobStart.Add(3*time.Hour))
	if len(hours) != 2 || hours[1].SampleCount != 4 || hours[1].Partial {
		t.Fatalf("the second hour must now be complete and closed: %+v", hours)
	}
	if days := f.days(t, jobDevice); len(days) != 1 || days[0].SampleCount != 8 {
		t.Fatalf("day after the late data = %+v", days)
	}
}

func TestAggregationClosesAnOpenHourOnceItHasEnded(t *testing.T) {
	f := newAggFixture(t, jobStart.Add(50*time.Minute), nil) // 01:20
	for i := 0; i < 4; i++ {
		at := jobStart.Add(time.Duration(i) * 15 * time.Minute)
		f.add(t, jobDevice, uint64(i+1), at, at.Add(time.Second))
	}

	if res := f.run(t); res.Windows != 1 {
		t.Fatalf("first run = %+v", res)
	}
	if hours := f.hours(t, jobDevice, jobStart, jobStart.Add(time.Hour)); len(hours) != 1 || !hours[0].Partial {
		t.Fatalf("an hour that has not ended must be partial: %+v", hours)
	}

	// The device stopped sending; the hour ends at 01:30.
	f.clk.Set(jobStart.Add(70 * time.Minute)) // 01:40
	if res := f.run(t); res.Windows != 1 || res.Days != 1 {
		t.Fatalf("closing run = %+v, want the finished hour recomputed once", res)
	}
	if hours := f.hours(t, jobDevice, jobStart, jobStart.Add(time.Hour)); len(hours) != 1 || hours[0].Partial || hours[0].SampleCount != 4 {
		t.Fatalf("a complete hour that has ended must no longer be partial: %+v", hours)
	}

	if res := f.run(t); res.Windows != 0 {
		t.Fatalf("the hour must be closed only once, got %+v", res)
	}
}

func TestAggregationPlacesABacklogInTheRightHours(t *testing.T) {
	now := jobStart.Add(5*time.Hour + 30*time.Second) // 06:00:30
	f := newAggFixture(t, now, nil)
	for k := 0; k < 20; k++ {
		at := jobStart.Add(time.Duration(k) * 15 * time.Minute)
		f.add(t, jobDevice, uint64(k+1), at, now.Add(-time.Second))
	}

	if res := f.run(t); res.Windows != 5 || res.Days != 1 || res.Failures != 0 {
		t.Fatalf("run = %+v; a five-hour backlog that arrives at once must update five hours", res)
	}
	hours := f.hours(t, jobDevice, jobStart, jobStart.Add(6*time.Hour))
	if len(hours) != 5 {
		t.Fatalf("hours = %d, want 5", len(hours))
	}
	for i, h := range hours {
		if h.SampleCount != 4 || h.Partial {
			t.Errorf("hour %d: %+v", i, h)
		}
	}
	if days := f.days(t, jobDevice); len(days) != 1 || days[0].SampleCount != 20 {
		t.Fatalf("day = %+v", days)
	}
}

func TestAggregationHandlesSeveralDevices(t *testing.T) {
	f := newAggFixture(t, jobStart.Add(70*time.Minute), nil)
	for i := 0; i < 4; i++ {
		at := jobStart.Add(time.Duration(i) * 15 * time.Minute)
		f.add(t, jobDevice, uint64(i+1), at, at.Add(time.Second))
		f.add(t, jobOther, uint64(i+1), at, at.Add(time.Second))
	}

	if res := f.run(t); res.Windows != 2 || res.Days != 2 {
		t.Fatalf("run = %+v, want one window and one day per device", res)
	}
	for _, dev := range []devices.DeviceID{jobDevice, jobOther} {
		if hours := f.hours(t, dev, jobStart, jobStart.Add(time.Hour)); len(hours) != 1 || hours[0].SampleCount != 4 {
			t.Errorf("%s: %+v", dev, hours)
		}
	}
}

type failingPut struct {
	*timeseries.MemoryStore
	failDevice devices.DeviceID
}

var _ timeseries.Store = failingPut{}

func (f failingPut) PutAggregate(ctx context.Context, g timeseries.Granularity, a telemetry.Aggregate) error {
	if a.Device == f.failDevice {
		return apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")
	}
	return f.MemoryStore.PutAggregate(ctx, g, a)
}

func TestAggregationKeepsItsStateWhenAWindowFails(t *testing.T) {
	failing := func(s *timeseries.MemoryStore) timeseries.Store { return failingPut{MemoryStore: s, failDevice: jobOther} }
	f := newAggFixture(t, jobStart.Add(70*time.Minute), failing)
	for i := 0; i < 4; i++ {
		at := jobStart.Add(time.Duration(i) * 15 * time.Minute)
		f.add(t, jobDevice, uint64(i+1), at, at.Add(time.Second))
		f.add(t, jobOther, uint64(i+1), at, at.Add(time.Second))
	}

	err := f.job.Run(bg)
	if apperr.CodeOf(err) != "aggregation_incomplete" {
		t.Fatalf("Run() error = %v, want aggregation_incomplete", err)
	}
	if res := f.job.Last(); res.Windows != 2 || res.Failures != 1 || res.Days != 1 {
		t.Fatalf("last = %+v", res)
	}
	if len(f.hours(t, jobDevice, jobStart, jobStart.Add(time.Hour))) != 1 || len(f.hours(t, jobOther, jobStart, jobStart.Add(time.Hour))) != 0 {
		t.Fatal("the healthy device must be aggregated and the failing one must not")
	}
	if _, found, _ := f.state.Get(bg, KeyAggregationWatermark); found {
		t.Fatal("a failed run must not move the watermark forward")
	}

	healed := f.jobOver(t, nil)
	if err := healed.Run(bg); err != nil {
		t.Fatalf("the repeated run must succeed once the database is back: %v", err)
	}
	if len(f.hours(t, jobOther, jobStart, jobStart.Add(time.Hour))) != 1 {
		t.Fatal("the repeated run must fill the missing aggregate")
	}
	if _, found, _ := f.state.Get(bg, KeyAggregationWatermark); !found {
		t.Fatal("a successful run must move the watermark forward")
	}
}

type failingIndex struct {
	timeseries.SampleIndex
}

func (failingIndex) RecentDeviceRanges(context.Context, time.Time) ([]timeseries.DeviceRange, error) {
	return nil, apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")
}

func TestAggregationReportsIndexFailures(t *testing.T) {
	f := newAggFixture(t, jobStart.Add(70*time.Minute), nil)
	agg, err := timeseries.NewAggregator(f.store, f.clk, 15*time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	job, err := NewAggregationJob(AggregationConfig{Index: failingIndex{f.store}, Aggregator: agg, State: f.state, Clock: f.clk})
	if err != nil {
		t.Fatal(err)
	}

	if err := job.Run(bg); apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("Run() error = %v, want unavailable", err)
	}
	if _, found, _ := f.state.Get(bg, KeyAggregationWatermark); found {
		t.Fatal("a failed run must not move the watermark forward")
	}
}

func TestAggregationStopsWhenTheContextEnds(t *testing.T) {
	f := newAggFixture(t, jobStart.Add(70*time.Minute), nil)
	f.add(t, jobDevice, 1, jobStart, jobStart.Add(time.Second))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.job.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context canceled", err)
	}
	if _, found, _ := f.state.Get(bg, KeyAggregationWatermark); found {
		t.Fatal("an interrupted run must not move the watermark forward")
	}
}

func TestNewAggregationJobValidation(t *testing.T) {
	store := timeseries.NewMemoryStore()
	agg, err := timeseries.NewAggregator(store, nil, time.Minute, 0)
	if err != nil {
		t.Fatal(err)
	}
	state := NewMemoryState()

	bad := []AggregationConfig{
		{Aggregator: agg, State: state},
		{Index: store, State: state},
		{Index: store, Aggregator: agg},
		{Index: store, Aggregator: agg, State: state, Workers: -1},
		{Index: store, Aggregator: agg, State: state, Overlap: -time.Second},
		{Index: store, Aggregator: agg, State: state, MaxCatchUp: -time.Second},
	}
	for i, cfg := range bad {
		if _, err := NewAggregationJob(cfg); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("case %d: err = %v, want invalid", i, err)
		}
	}
	job, err := NewAggregationJob(AggregationConfig{Index: store, Aggregator: agg, State: state})
	if err != nil {
		t.Fatalf("a valid configuration was rejected: %v", err)
	}
	if j := job.Job(time.Minute); j.Name != "aggregation" || j.Every != time.Minute || j.Run == nil || !j.RunAtStart {
		t.Fatalf("Job() = %+v", j)
	}
}
