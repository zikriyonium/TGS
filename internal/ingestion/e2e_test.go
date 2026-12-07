package ingestion_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/ingestion/pgdirectory"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/mqttx"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/simulation"
	"github.com/zikriyonium/TGS/internal/telemetry"
	tspg "github.com/zikriyonium/TGS/internal/timeseries/pgstore"
)

func TestEndToEndThroughMosquittoAndPostgres(t *testing.T) {
	dbURL := os.Getenv("TGS_TEST_DATABASE_URL")
	mqttURL := os.Getenv("TGS_TEST_MQTT_URL")
	if dbURL == "" || mqttURL == "" {
		t.Skip("TGS_TEST_DATABASE_URL and TGS_TEST_MQTT_URL are not set; skipping the end-to-end test")
	}
	ctx := context.Background()

	pool, err := postgres.Connect(ctx, postgres.Options{URL: dbURL})
	if err != nil {
		t.Fatalf("postgres.Connect() error = %v", err)
	}
	t.Cleanup(pool.Close)

	sc := simulation.Chaos(simStart, 8, 30*time.Minute, time.Minute, 21)
	res, err := simulation.Run(sc)
	if err != nil {
		t.Fatal(err)
	}
	sum := simulation.Summarize(res)

	for _, st := range sc.Stations {
		if err := pgdirectory.Register(ctx, pool, st.Device, true); err != nil {
			t.Fatalf("registering %s: %v", st.Device, err)
		}
	}

	receiveTime := time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC)
	store, err := tspg.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsurePartitions(ctx, receiveTime, 2); err != nil {
		t.Fatalf("EnsurePartitions() error = %v", err)
	}

	registry, err := pgdirectory.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	latest := telemetry.NewLatestStore()
	dead := ingestion.NewMemoryDeadLetter(1000)
	proc, err := ingestion.NewProcessor(ingestion.ProcessorConfig{
		Directory: registry, Store: store, Latest: latest, DeadLetter: dead,
		Clock: clock.NewFake(receiveTime),
	})
	if err != nil {
		t.Fatal(err)
	}

	suffix := time.Now().UnixNano()
	worker, err := mqttx.Connect(ctx, mqttx.Options{BrokerURL: mqttURL, ClientID: fmt.Sprintf("tgs-test-worker-%d", suffix), CleanSession: true})
	if err != nil {
		t.Fatalf("worker connect error = %v", err)
	}
	t.Cleanup(worker.Close)
	if err := ingestion.Subscribe(worker, proc); err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}

	publisher, err := mqttx.Connect(ctx, mqttx.Options{BrokerURL: mqttURL, ClientID: fmt.Sprintf("tgs-test-sim-%d", suffix), CleanSession: true})
	if err != nil {
		t.Fatalf("publisher connect error = %v", err)
	}
	t.Cleanup(publisher.Close)

	published, err := simulation.PublishAll(ctx, publisher, res)
	if err != nil || published != sum.Deliveries {
		t.Fatalf("PublishAll() = %d, %v; want %d messages", published, err, sum.Deliveries)
	}

	deadline := time.Now().Add(60 * time.Second)
	for {
		s := proc.Stats()
		if s.Stored+s.Duplicates+s.Rejected >= int64(published) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the worker: %+v, want %d messages", s, published)
		}
		time.Sleep(50 * time.Millisecond)
	}

	stats := proc.Stats()
	if stats.Stored != int64(sum.Unique) || stats.Rejected != 0 || stats.Duplicates < int64(sum.Duplicates) {
		t.Fatalf("stats = %+v, simulation summary = %+v", stats, sum)
	}
	if len(dead.Entries()) != 0 {
		t.Fatalf("dead letters = %d, want 0", len(dead.Entries()))
	}

	var rows int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM telemetry_samples WHERE device_id LIKE 'ESP32-S3-SIM-%'`).Scan(&rows)
	if err != nil || rows != sum.Unique {
		t.Fatalf("rows in telemetry_samples = %d (err=%v), want %d", rows, err, sum.Unique)
	}

	for device, want := range newestKeys(res) {
		got, ok := latest.Get(want.Device)
		if !ok || got.Key != want {
			t.Errorf("%s: live state = %v (found=%v), want %v", device, got.Key, ok, want)
		}
	}
}
