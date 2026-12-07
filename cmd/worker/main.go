// Command worker receives telemetry from the MQTT broker and stores it.
//
// Environment: TGS_DATABASE_URL and TGS_MQTT_URL are required. Optional:
// TGS_MQTT_CLIENT_ID (default tgs-worker-1), TGS_MQTT_USERNAME,
// TGS_MQTT_PASSWORD, and the common TGS_* settings (TGS_HTTP_ADDR is the
// health endpoint address; set it to a free port when running next to the API).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/ingestion/pgdirectory"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/buildinfo"
	"github.com/zikriyonium/TGS/internal/platform/config"
	"github.com/zikriyonium/TGS/internal/platform/httpserver"
	"github.com/zikriyonium/TGS/internal/platform/logging"
	"github.com/zikriyonium/TGS/internal/platform/mqttx"
	"github.com/zikriyonium/TGS/internal/platform/observability"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/platform/retry"
	tspg "github.com/zikriyonium/TGS/internal/timeseries/pgstore"
)

const partitionDaysAhead = 7

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	logger, err := logging.New(os.Stdout, cfg.LogLevel, cfg.LogFormat, cfg.ServiceName)
	if err != nil {
		return err
	}

	dbURL := os.Getenv("TGS_DATABASE_URL")
	mqttURL := os.Getenv("TGS_MQTT_URL")
	if dbURL == "" || mqttURL == "" {
		return apperr.New(apperr.KindInvalid, "config_invalid", "TGS_DATABASE_URL and TGS_MQTT_URL must be set")
	}
	clientID := os.Getenv("TGS_MQTT_CLIENT_ID")
	if clientID == "" {
		clientID = "tgs-worker-1"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.Connect(ctx, postgres.Options{URL: dbURL})
	if err != nil {
		return err
	}
	defer pool.Close()

	store, err := tspg.New(pool)
	if err != nil {
		return err
	}
	registry, err := pgdirectory.New(pool)
	if err != nil {
		return err
	}
	directory, err := ingestion.NewCachedDirectory(registry, nil, time.Minute, 100000)
	if err != nil {
		return err
	}
	processor, err := ingestion.NewProcessor(ingestion.ProcessorConfig{
		Directory:  directory,
		Store:      store,
		DeadLetter: ingestion.NewLogDeadLetter(logger),
		Logger:     logger,
	})
	if err != nil {
		return err
	}

	ensurePartitions := func() {
		created, err := store.EnsurePartitions(ctx, time.Now(), partitionDaysAhead)
		if err != nil {
			logger.Error("could not create telemetry partitions", "error", err)
			return
		}
		if created > 0 {
			logger.Info("created telemetry partitions", "count", created)
		}
	}
	ensurePartitions()
	go func() {
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				ensurePartitions()
			}
		}
	}()

	var client *mqttx.Client
	connectPolicy := retry.Policy{MaxAttempts: 10, InitialDelay: time.Second, MaxDelay: 30 * time.Second, Multiplier: 2}
	err = retry.Do(ctx, connectPolicy, func(ctx context.Context) error {
		c, err := mqttx.Connect(ctx, mqttx.Options{
			BrokerURL: mqttURL,
			ClientID:  clientID,
			Username:  os.Getenv("TGS_MQTT_USERNAME"),
			Password:  os.Getenv("TGS_MQTT_PASSWORD"),
			Logger:    logger,
		})
		if err != nil {
			logger.Warn("could not connect to the MQTT broker", "error", err)
			return err
		}
		client = c
		return nil
	})
	if err != nil {
		return err
	}
	defer client.Close()

	if err := ingestion.Subscribe(client, processor); err != nil {
		return err
	}

	health := observability.NewHealth(2 * time.Second)
	if err := health.Register("database", postgres.HealthCheck(pool)); err != nil {
		return err
	}
	if err := health.Register("mqtt", func(context.Context) error {
		if !client.Connected() {
			return apperr.New(apperr.KindUnavailable, "mqtt_disconnected", "not connected to the MQTT broker")
		}
		return nil
	}); err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.LiveHandler())
	mux.Handle("GET /readyz", health.ReadyHandler())
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           mux,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}

	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				logger.Info("shutdown signal received")
				health.SetNotReady()
				return
			case <-ticker.C:
				s := processor.Stats()
				logger.Info("ingestion statistics",
					"received", s.Received, "stored", s.Stored, "duplicates", s.Duplicates,
					"rejected", s.Rejected, "missing_records", s.MissingRecords)
			}
		}
	}()

	logger.Info("starting worker", "build", buildinfo.String(), "env", cfg.Env, "mqtt_client_id", clientID)
	if err := httpserver.Run(ctx, srv, cfg.ShutdownTimeout); err != nil {
		return err
	}
	logger.Info("worker stopped cleanly")
	return nil
}
