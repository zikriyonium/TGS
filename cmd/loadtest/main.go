// Command loadtest publishes a simulated fleet to the MQTT broker while a
// worker is running, then checks the database: every record stored exactly
// once, the counts of every device, nothing in the dead-letter table, the
// hourly aggregates, and how fast it all went. It exits with status 1 when a
// check fails.
//
// Needed before it runs: migrations applied, `cmd/seed` run for at least as
// many stations, and `cmd/worker` running against the same database and
// broker.
//
// Environment: TGS_DATABASE_URL and TGS_MQTT_URL (or the flags).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/loadtest"
	"github.com/zikriyonium/TGS/internal/platform/mqttx"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/simulation"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

const simDevices = "ESP32-S3-SIM-%"

func main() {
	failed, err := run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "loadtest: %v\n", err)
		os.Exit(1)
	}
	if failed {
		os.Exit(1)
	}
}

func scalar(ctx context.Context, pool *pgxpool.Pool, query string, args ...any) (int, error) {
	var n int
	if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		return 0, postgres.MapError(err)
	}
	return n, nil
}

func storedCounts(ctx context.Context, pool *pgxpool.Pool) (map[devices.DeviceID]loadtest.DeviceCounts, error) {
	rows, err := pool.Query(ctx, `
		SELECT device_id, count(*), count(*) FILTER (WHERE clock_synced)
		FROM telemetry_samples
		WHERE device_id LIKE $1
		GROUP BY device_id`, simDevices)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	out := make(map[devices.DeviceID]loadtest.DeviceCounts)
	for rows.Next() {
		var id string
		var stored, synced int
		if err := rows.Scan(&id, &stored, &synced); err != nil {
			return nil, postgres.MapError(err)
		}
		out[devices.DeviceID(id)] = loadtest.DeviceCounts{Stored: stored, Synced: synced}
	}
	return out, postgres.MapError(rows.Err())
}

func aggregatedCounts(ctx context.Context, pool *pgxpool.Pool) (map[devices.DeviceID]int, error) {
	rows, err := pool.Query(ctx, `
		SELECT device_id, sum(sample_count)::bigint
		FROM telemetry_aggregates
		WHERE granularity = 'hour' AND device_id LIKE $1
		GROUP BY device_id`, simDevices)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	out := make(map[devices.DeviceID]int)
	for rows.Next() {
		var id string
		var total int64
		if err := rows.Scan(&id, &total); err != nil {
			return nil, postgres.MapError(err)
		}
		out[devices.DeviceID(id)] = int(total)
	}
	return out, postgres.MapError(rows.Err())
}

// waitFor calls cond every interval until it is true, fails or timeout passes.
func waitFor(ctx context.Context, timeout, every time.Duration, cond func() (bool, error)) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := cond()
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(every):
		}
	}
}

func run() (bool, error) {
	name := flag.String("scenario", "chaos", "scenario: baseline or chaos")
	stations := flag.Int("stations", 1000, "number of simulated stations (seed must have created them)")
	duration := flag.Duration("duration", 30*time.Minute, "simulated time span")
	interval := flag.Duration("interval", time.Minute, "time between samples")
	seed := flag.Uint64("seed", 1, "seed; the same seed gives the same data")
	startText := flag.String("start", "", "first sample time (RFC 3339); default: a recent IST hour boundary")
	dbURL := flag.String("database-url", os.Getenv("TGS_DATABASE_URL"), "PostgreSQL address (default: TGS_DATABASE_URL)")
	mqttURL := flag.String("mqtt-url", os.Getenv("TGS_MQTT_URL"), "MQTT broker address (default: TGS_MQTT_URL)")
	timeout := flag.Duration("timeout", 10*time.Minute, "how long to wait for every record to be stored")
	aggTimeout := flag.Duration("aggregate-timeout", 4*time.Minute, "how long to wait for the hourly aggregates")
	minRate := flag.Float64("min-rate", 100, "minimum messages per second the pipeline must sustain")
	skipAggregates := flag.Bool("skip-aggregates", false, "do not check the hourly aggregates")
	allowExisting := flag.Bool("allow-existing", false, "continue although simulated records are already stored")
	flag.Parse()

	if *dbURL == "" || *mqttURL == "" {
		return false, fmt.Errorf("a database and a broker address are required (TGS_DATABASE_URL and TGS_MQTT_URL)")
	}

	// Device times must be recent: aggregation only looks back about two weeks,
	// and a clock in the future is refused.
	var start time.Time
	if *startText == "" {
		s, _ := timeseries.HourWindow(time.Now().UTC().Add(-*duration - time.Hour))
		start = s
	} else {
		parsed, err := time.Parse(time.RFC3339, *startText)
		if err != nil {
			return false, fmt.Errorf("-start: %w", err)
		}
		start = parsed.UTC()
	}

	var sc simulation.Scenario
	switch *name {
	case "baseline":
		sc = simulation.Baseline(start, *stations, *duration, *interval, *seed)
	case "chaos":
		sc = simulation.Chaos(start, *stations, *duration, *interval, *seed)
	default:
		return false, fmt.Errorf("unknown scenario %q: use baseline or chaos", *name)
	}
	res, err := simulation.Run(sc)
	if err != nil {
		return false, err
	}
	exp := loadtest.Expect(res)
	fmt.Printf("scenario %s: %d stations, %d messages (%d distinct records), first sample %s\n",
		sc.Name, len(sc.Stations), exp.Messages, exp.Unique, start.Format(time.RFC3339))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	began := time.Now()

	pool, err := postgres.Connect(ctx, postgres.Options{URL: *dbURL})
	if err != nil {
		return false, err
	}
	defer pool.Close()

	registered, err := scalar(ctx, pool, `SELECT count(*) FROM devices WHERE device_id LIKE $1`, simDevices)
	if err != nil {
		return false, err
	}
	if registered < *stations {
		return false, fmt.Errorf("found %d simulated devices but need %d: run cmd/seed first", registered, *stations)
	}
	existing, err := scalar(ctx, pool, `SELECT count(*) FROM telemetry_samples WHERE device_id LIKE $1`, simDevices)
	if err != nil {
		return false, err
	}
	if existing > 0 && !*allowExisting {
		return false, fmt.Errorf("%d simulated records are already stored; start from an empty database or pass -allow-existing", existing)
	}

	client, err := mqttx.Connect(ctx, mqttx.Options{
		BrokerURL:    *mqttURL,
		ClientID:     fmt.Sprintf("tgs-loadtest-%d", time.Now().UnixNano()),
		CleanSession: true,
	})
	if err != nil {
		return false, err
	}
	defer client.Close()

	var checks []loadtest.Check
	add := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, loadtest.Check{Name: name, OK: ok, Detail: fmt.Sprintf(format, args...)})
	}

	publishStart := time.Now()
	published, err := simulation.PublishAll(ctx, client, res)
	if err != nil {
		return false, fmt.Errorf("publishing stopped after %d messages: %w", published, err)
	}
	publishTime := time.Since(publishStart)
	add("every message was published", published == exp.Messages, "%d of %d in %s", published, exp.Messages, publishTime.Round(time.Millisecond))

	var storedAt time.Time
	stored := 0
	allStored, err := waitFor(ctx, *timeout, 500*time.Millisecond, func() (bool, error) {
		n, err := scalar(ctx, pool, `SELECT count(*) FROM telemetry_samples WHERE device_id LIKE $1`, simDevices)
		if err != nil {
			return false, err
		}
		stored = n - existing
		if stored >= exp.Unique {
			storedAt = time.Now()
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return false, err
	}
	add("every record was stored once", allStored && stored == exp.Unique, "%d of %d distinct records stored", stored, exp.Unique)

	if allStored {
		elapsed := storedAt.Sub(publishStart)
		rate := loadtest.Rate(exp.Messages, elapsed)
		add("throughput", rate >= *minRate, "%.0f messages/s (%d messages in %s); required at least %.0f", rate, exp.Messages, elapsed.Round(time.Millisecond), *minRate)
	} else {
		add("throughput", false, "not measured: the records were not all stored within %s", *timeout)
	}

	got, err := storedCounts(ctx, pool)
	if err != nil {
		return false, err
	}
	if existing > 0 {
		add("counts of every device", true, "skipped: records existed before the test")
	} else {
		mismatches := loadtest.CompareStored(exp.Devices, got)
		add("counts of every device", len(mismatches) == 0, "%d devices checked, %d differ %s", len(exp.Devices), len(mismatches), loadtest.Describe(mismatches, 5))
	}

	dead, err := scalar(ctx, pool, `SELECT count(*) FROM dead_letters WHERE created_at >= $1`, began.Add(-time.Minute))
	if err != nil {
		return false, err
	}
	add("nothing went to the dead-letter table", dead == 0, "%d dead letters", dead)

	if *skipAggregates {
		add("hourly aggregates", true, "skipped")
	} else {
		var last []loadtest.Mismatch
		matched, err := waitFor(ctx, *aggTimeout, 5*time.Second, func() (bool, error) {
			sums, err := aggregatedCounts(ctx, pool)
			if err != nil {
				return false, err
			}
			last = loadtest.CompareSynced(exp.Devices, sums, "aggregated samples")
			return len(last) == 0, nil
		})
		if err != nil {
			return false, err
		}
		add("hourly aggregates add up", matched, "%d devices checked, %d differ %s", len(exp.Devices), len(last), loadtest.Describe(last, 5))
	}

	alerts, err := scalar(ctx, pool, `SELECT count(*) FROM alerts a JOIN devices d ON d.device_id = a.device_id WHERE d.device_id LIKE $1`, simDevices)
	if err != nil {
		return false, err
	}
	add("alerts raised (information)", true, "%d alerts of simulated devices", alerts)

	title := fmt.Sprintf("Load test: %d stations, %d messages", len(sc.Stations), exp.Messages)
	fmt.Printf("\n%s\n%s", title, loadtest.Text(checks))
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
			_, _ = f.WriteString(loadtest.Markdown(title, checks) + "\n")
			_ = f.Close()
		}
	}
	return loadtest.Failed(checks), nil
}
