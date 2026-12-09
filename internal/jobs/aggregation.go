package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

// KeyAggregationWatermark is the State key holding the time of the last
// successful aggregation run. Samples received since then (minus a small
// overlap) are looked at again.
const KeyAggregationWatermark = "aggregation.received_watermark"

// KeyLastClosedHour is the State key holding the start of the last hour whose
// aggregate has been recomputed after the hour ended. The retention job
// refuses to drop raw data that is newer than this.
const KeyLastClosedHour = "aggregation.last_closed_hour"

const defaultStartLookback = time.Hour

const defaultOverlap = 2 * time.Minute

const defaultMaxCatchUp = 72 * time.Hour

const defaultWorkers = 4

const maxHoursPerDevice = 24 * 15

const maxCloseoutHours = 48

const maxLookbackDays = 15

// AggregationConfig configures an AggregationJob.
type AggregationConfig struct {
	// Index tells which windows have new or late samples. Required.
	Index timeseries.SampleIndex

	// Aggregator computes and stores the aggregates. Required.
	Aggregator *timeseries.Aggregator

	// State remembers how far the job has got. Required.
	State State

	// Clock supplies the current time. Nil uses the system clock. It should
	// be the clock of the Aggregator, so that open windows are labelled
	// consistently.
	Clock clock.Clock

	// Logger receives progress messages. Nil uses slog.Default().
	Logger *slog.Logger

	// Overlap is how far before the last run the search for new samples
	// starts, to tolerate samples that become visible late. Zero selects
	// 2 minutes.
	Overlap time.Duration

	// MaxCatchUp limits how far back a run looks after a long stop. Zero
	// selects 72 hours.
	MaxCatchUp time.Duration

	// Workers is the number of windows computed in parallel. Zero selects 4.
	Workers int
}

// AggregationResult describes the last run.
type AggregationResult struct {
	// Windows is the number of hourly windows recomputed.
	Windows int

	// Days is the number of daily aggregates recomputed.
	Days int

	// Failures is the number of windows or days that failed.
	Failures int
}

// AggregationJob keeps the hourly and daily aggregates up to date.
//
// Each run recomputes:
//   - every hour that covers the device time of samples received since the
//     last run, so late data and the backlog after an outage land in the
//     right hours, and
//   - every hour that ended since the last run, once, so that its partial
//     flag no longer says "still open".
//
// Daily aggregates are then rebuilt from the hourly ones. The state is moved
// forward only when the whole run succeeded, so a failed run is simply
// repeated; recomputing a window is safe.
type AggregationJob struct {
	cfg AggregationConfig

	mu   sync.Mutex
	last AggregationResult
}

// NewAggregationJob creates an AggregationJob.
func NewAggregationJob(cfg AggregationConfig) (*AggregationJob, error) {
	if cfg.Index == nil || cfg.Aggregator == nil || cfg.State == nil {
		return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", "index, aggregator and state are required")
	}
	if cfg.Overlap < 0 || cfg.MaxCatchUp < 0 || cfg.Workers < 0 {
		return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", "overlap, catch-up and workers must not be negative")
	}
	if cfg.Overlap == 0 {
		cfg.Overlap = defaultOverlap
	}
	if cfg.MaxCatchUp == 0 {
		cfg.MaxCatchUp = defaultMaxCatchUp
	}
	if cfg.Workers == 0 {
		cfg.Workers = defaultWorkers
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &AggregationJob{cfg: cfg}, nil
}

// Job returns the job to hand to a Runner.
func (j *AggregationJob) Job(every time.Duration) Job {
	return Job{Name: "aggregation", Every: every, Timeout: 5 * time.Minute, RunAtStart: true, Run: j.Run}
}

// Last returns the result of the most recent run.
func (j *AggregationJob) Last() AggregationResult {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.last
}

func (j *AggregationJob) setLast(r AggregationResult) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.last = r
}

type window struct {
	device devices.DeviceID
	unix   int64
}

func (w window) start() time.Time { return time.Unix(w.unix, 0).UTC() }

func hourStart(t time.Time) time.Time {
	s, _ := timeseries.HourWindow(t)
	return s
}

// Run executes one pass.
func (j *AggregationJob) Run(ctx context.Context) error {
	cfg := j.cfg
	now := cfg.Clock.Now().UTC()
	currentHour := hourStart(now)

	since, err := j.since(ctx, now)
	if err != nil {
		return err
	}
	ranges, err := cfg.Index.RecentDeviceRanges(ctx, since)
	if err != nil {
		return err
	}

	work := make(map[window]struct{})
	oldest := now.Add(-maxLookbackDays * 24 * time.Hour)
	for _, r := range ranges {
		from := r.From
		if from.Before(oldest) {
			from = oldest
		}
		count := 0
		for h, last := hourStart(from), hourStart(r.To); !h.After(last); h = h.Add(time.Hour) {
			count++
			if count > maxHoursPerDevice {
				cfg.Logger.Warn("aggregation range truncated", "device", string(r.Device))
				break
			}
			work[window{device: r.Device, unix: h.Unix()}] = struct{}{}
		}
	}

	lastClosed, found, err := cfg.State.Get(ctx, KeyLastClosedHour)
	if err != nil {
		return err
	}
	if !found {
		lastClosed = currentHour.Add(-2 * time.Hour)
	}
	startHour := lastClosed.Add(time.Hour)
	if floor := currentHour.Add(-maxCloseoutHours * time.Hour); startHour.Before(floor) {
		startHour = floor
	}
	for h := startHour; h.Before(currentHour); h = h.Add(time.Hour) {
		devs, err := cfg.Index.DevicesWithSamples(ctx, h, h.Add(time.Hour))
		if err != nil {
			return err
		}
		for _, d := range devs {
			work[window{device: d, unix: h.Unix()}] = struct{}{}
		}
	}

	var mu sync.Mutex
	var firstErr error
	var res AggregationResult
	days := make(map[window]struct{})
	failed := func(err error) {
		res.Failures++
		if firstErr == nil {
			firstErr = err
		}
	}

	hours := sortedWindows(work)
	res.Windows = len(hours)
	runPool(ctx, cfg.Workers, hours, func(w window) {
		_, err := cfg.Aggregator.AggregateHour(ctx, w.device, w.start())
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			failed(err)
			return
		}
		dayStart, _ := timeseries.DayWindow(w.start())
		days[window{device: w.device, unix: dayStart.Unix()}] = struct{}{}
	})

	dayTasks := sortedWindows(days)
	res.Days = len(dayTasks)
	runPool(ctx, cfg.Workers, dayTasks, func(w window) {
		_, err := cfg.Aggregator.AggregateDay(ctx, w.device, w.start())
		if err != nil {
			mu.Lock()
			failed(err)
			mu.Unlock()
		}
	})

	j.setLast(res)
	if res.Windows > 0 || res.Days > 0 {
		cfg.Logger.Info("aggregation run", "windows", res.Windows, "days", res.Days, "failures", res.Failures)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if firstErr != nil {
		return apperr.Wrap(apperr.KindUnavailable, "aggregation_incomplete",
			fmt.Sprintf("%d aggregation windows failed", res.Failures), firstErr)
	}

	if err := cfg.State.Set(ctx, KeyAggregationWatermark, now); err != nil {
		return err
	}
	return cfg.State.Set(ctx, KeyLastClosedHour, currentHour.Add(-time.Hour))
}

func (j *AggregationJob) since(ctx context.Context, now time.Time) (time.Time, error) {
	watermark, found, err := j.cfg.State.Get(ctx, KeyAggregationWatermark)
	if err != nil {
		return time.Time{}, err
	}
	if !found {
		watermark = now.Add(-defaultStartLookback)
	}
	if floor := now.Add(-j.cfg.MaxCatchUp); watermark.Before(floor) {
		watermark = floor
	}
	return watermark.Add(-j.cfg.Overlap), nil
}

func sortedWindows(set map[window]struct{}) []window {
	out := make([]window, 0, len(set))
	for w := range set {
		out = append(out, w)
	}
	slices.SortFunc(out, func(a, b window) int {
		if c := strings.Compare(string(a.device), string(b.device)); c != 0 {
			return c
		}
		switch {
		case a.unix < b.unix:
			return -1
		case a.unix > b.unix:
			return 1
		}
		return 0
	})
	return out
}

// runPool calls fn for every task using at most workers goroutines. Tasks
// still waiting when ctx ends are skipped.
func runPool(ctx context.Context, workers int, tasks []window, fn func(window)) {
	queue := make(chan window)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for w := range queue {
				if ctx.Err() != nil {
					continue
				}
				fn(w)
			}
		}()
	}
	for _, w := range tasks {
		queue <- w
	}
	close(queue)
	wg.Wait()
}
