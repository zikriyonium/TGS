// Command worker receives telemetry from the MQTT broker, stores it, sends
// commands to devices and handles their answers, and runs the background
// jobs: aggregation, alerts, notifications, commands, partitions, retention
// and dead-letter cleanup.
//
// Environment: TGS_DATABASE_URL and TGS_MQTT_URL are required. Optional:
// TGS_MQTT_CLIENT_ID (default tgs-worker-1), TGS_MQTT_USERNAME,
// TGS_MQTT_PASSWORD, TGS_RAW_WINDOW_DAYS (default 14, at most 90),
// TGS_SAMPLE_INTERVAL (expected time between samples, default 15s), and the
// common TGS_* settings (TGS_HTTP_ADDR is the health endpoint address; set it
// to a free port when running next to the API).
//
// Push notifications are off unless TGS_FCM_CREDENTIALS_FILE names the
// Firebase service-account key file.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	alertspg "github.com/zikriyonium/TGS/internal/alerts/pgstore"
	"github.com/zikriyonium/TGS/internal/commands"
	commandspg "github.com/zikriyonium/TGS/internal/commands/pgstore"
	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/ingestion/pgdeadletter"
	"github.com/zikriyonium/TGS/internal/ingestion/pgdirectory"
	"github.com/zikriyonium/TGS/internal/jobs"
	"github.com/zikriyonium/TGS/internal/jobs/pgjobs"
	"github.com/zikriyonium/TGS/internal/notify"
	notifypg "github.com/zikriyonium/TGS/internal/notify/pgstore"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/buildinfo"
	"github.com/zikriyonium/TGS/internal/platform/config"
	"github.com/zikriyonium/TGS/internal/platform/httpserver"
	"github.com/zikriyonium/TGS/internal/platform/logging"
	"github.com/zikriyonium/TGS/internal/platform/mqttx"
	"github.com/zikriyonium/TGS/internal/platform/observability"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/platform/retry"
	"github.com/zikriyonium/TGS/internal/push/fcm"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
	"github.com/zikriyonium/TGS/internal/timeseries"
	tspg "github.com/zikriyonium/TGS/internal/timeseries/pgstore"
)

const partitionDaysAhead = 7

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func envInt(name string, def int) (int, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, apperr.New(apperr.KindInvalid, "config_invalid", name+" must be a whole number")
	}
	return n, nil
}

func envDuration(name string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, apperr.New(apperr.KindInvalid, "config_invalid", name+" must be a positive duration such as 15s")
	}
	return d, nil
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
	rawWindowDays, err := envInt("TGS_RAW_WINDOW_DAYS", timeseries.DefaultRawWindowDays)
	if err != nil {
		return err
	}
	if err := timeseries.ValidateRawWindowDays(rawWindowDays); err != nil {
		return err
	}
	sampleInterval, err := envDuration("TGS_SAMPLE_INTERVAL", 15*time.Second)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.Connect(ctx, postgres.Options{URL: dbURL})
	if err != nil {
		return err
	}
	defer pool.Close()

	logger, stopAudit, auditPurge, err := startAudit(logger, pool, "worker")
	if err != nil {
		return err
	}
	defer stopAudit()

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
	deadLetters, err := pgdeadletter.New(pool)
	if err != nil {
		return err
	}
	processor, err := ingestion.NewProcessor(ingestion.ProcessorConfig{
		Directory:  directory,
		Store:      store,
		DeadLetter: deadLetters,
		Logger:     logger,
	})
	if err != nil {
		return err
	}

	// Partitions must exist before the first message arrives; the job keeps
	// creating them afterwards.
	if created, err := store.EnsurePartitions(ctx, time.Now(), partitionDaysAhead+1); err != nil {
		return err
	} else if created > 0 {
		logger.Info("created telemetry partitions", "count", created)
	}

	// The broker connection comes first: the command job publishes through it.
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

	state, err := pgjobs.NewState(pool)
	if err != nil {
		return err
	}
	locker, err := pgjobs.NewLocker(pool)
	if err != nil {
		return err
	}
	aggregator, err := timeseries.NewAggregator(store, nil, sampleInterval, 0)
	if err != nil {
		return err
	}
	aggregation, err := jobs.NewAggregationJob(jobs.AggregationConfig{
		Index: store, Aggregator: aggregator, State: state, Logger: logger,
	})
	if err != nil {
		return err
	}
	partitionsJob, err := jobs.EnsurePartitionsJob(store, nil, partitionDaysAhead, logger)
	if err != nil {
		return err
	}
	retentionJob, err := jobs.RetentionJob(store, state, nil, rawWindowDays, logger)
	if err != nil {
		return err
	}
	purgeJob, err := jobs.DeadLetterPurgeJob(deadLetters, nil, 30*24*time.Hour, logger)
	if err != nil {
		return err
	}

	alertStore, err := alertspg.New(pool)
	if err != nil {
		return err
	}
	stationRepo, err := stationspg.New(pool)
	if err != nil {
		return err
	}
	alertEngine, err := alerts.NewEngine(alerts.Config{Store: alertStore, Stations: stationRepo, Overrides: alertStore, Logger: logger})
	if err != nil {
		return err
	}

	commandStore, err := commandspg.New(pool)
	if err != nil {
		return err
	}
	commandService, err := commands.NewService(commands.Config{
		Store: commandStore, Stations: stationRepo, Publisher: client, Logger: logger,
	})
	if err != nil {
		return err
	}

	allJobs := []jobs.Job{
		auditPurge,
		{Name: "partitions", Every: 6 * time.Hour, Timeout: time.Minute, Run: partitionsJob},
		aggregation.Job(time.Minute),
		alerts.Job(alertEngine, store, 30*time.Second),
		commands.Job(commandService, 5*time.Second),
		{Name: "retention", Every: 6 * time.Hour, Timeout: 10 * time.Minute, Run: retentionJob},
		{Name: "dead-letter-purge", Every: 24 * time.Hour, Timeout: time.Minute, Run: purgeJob},
	}

	if path := os.Getenv("TGS_FCM_CREDENTIALS_FILE"); path != "" {
		credentials, err := os.ReadFile(path)
		if err != nil {
			return apperr.New(apperr.KindInvalid, "config_invalid", "TGS_FCM_CREDENTIALS_FILE cannot be read")
		}
		sender, err := fcm.New(fcm.Config{CredentialsJSON: credentials}, nil)
		if err != nil {
			return err
		}
		notifyStore, err := notifypg.New(pool)
		if err != nil {
			return err
		}
		notifier, err := notify.NewService(notify.Config{Store: notifyStore, Sender: sender, Logger: logger})
		if err != nil {
			return err
		}
		allJobs = append(allJobs, notify.Job(notifier, 15*time.Second))
		logger.Info("push notifications are on")
	} else {
		logger.Info("push notifications are off (TGS_FCM_CREDENTIALS_FILE is not set)")
	}

	runner, err := jobs.NewRunner(locker, logger, allJobs...)
	if err != nil {
		return err
	}
	if err := startMetrics(ctx, logger, pool, runner, processor); err != nil {
		return err
	}
	jobsDone := make(chan struct{})
	go func() {
		defer close(jobsDone)
		runner.Run(ctx)
	}()

	if err := ingestion.Subscribe(client, processor); err != nil {
		return err
	}
	if err := client.Subscribe(commands.AckFilter, 1, commandService.HandleAck); err != nil {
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

	logger.Info("starting worker", "build", buildinfo.String(), "env", cfg.Env, "mqtt_client_id", clientID,
		"raw_window_days", rawWindowDays, "sample_interval", sampleInterval.String())
	runErr := httpserver.Run(ctx, srv, cfg.ShutdownTimeout)

	stop()
	<-jobsDone
	if runErr != nil {
		return runErr
	}
	logger.Info("worker stopped cleanly")
	return nil
}
