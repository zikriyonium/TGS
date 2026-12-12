package notify

import (
	"context"
	"log/slog"
	"time"

	"github.com/zikriyonium/TGS/internal/jobs"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/push"
)

const defaultMaxAge = 6 * time.Hour

const defaultMaxAttempts = 8

const defaultBatchSize = 100

const fanOutLimit = 200

const finishedRetention = 30 * 24 * time.Hour

const purgeEvery = time.Hour

// Config configures a Service.
type Config struct {
	// Store keeps the notifications. Required.
	Store Store

	// Sender sends them. Required.
	Sender push.Sender

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// Logger receives messages. Nil uses slog.Default().
	Logger *slog.Logger

	// MaxAge is how old an alert event may be and still be notified. Zero
	// selects 6 hours.
	MaxAge time.Duration

	// MaxAttempts is how often one notification is tried. Zero selects 8.
	MaxAttempts int

	// BatchSize is how many notifications one run sends. Zero selects 100.
	BatchSize int
}

// RunResult says what one run did.
type RunResult struct {
	Events        int
	Expired       int
	Queued        int
	Sent          int
	Retried       int
	Failed        int
	TokensRemoved int
}

// Service creates and sends notifications. Only one run may be active at a
// time (the job runner's lock takes care of that).
type Service struct {
	cfg       Config
	lastPurge time.Time
}

// NewService creates a Service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Sender == nil {
		return nil, apperr.New(apperr.KindInvalid, "notify_config_invalid", "a store and a sender are required")
	}
	if cfg.MaxAge < 0 || cfg.MaxAttempts < 0 || cfg.BatchSize < 0 {
		return nil, apperr.New(apperr.KindInvalid, "notify_config_invalid", "the maximum age, attempts and batch size must not be negative")
	}
	if cfg.MaxAge == 0 {
		cfg.MaxAge = defaultMaxAge
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = defaultMaxAttempts
	}
	if cfg.BatchSize == 0 {
		cfg.BatchSize = defaultBatchSize
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Service{cfg: cfg}, nil
}

// Backoff is how long to wait before the next attempt after a failed one:
// 1, 2, 4, 8 minutes and then 15 minutes. The push service asks for at least a
// minute after a rejected send.
func Backoff(attempts int) time.Duration {
	if attempts < 0 {
		attempts = 0
	}
	if attempts > 4 {
		return 15 * time.Minute
	}
	d := time.Minute << attempts
	if d > 15*time.Minute {
		return 15 * time.Minute
	}
	return d
}

// RunOnce processes new alert events and sends what is due.
func (s *Service) RunOnce(ctx context.Context) (RunResult, error) {
	var res RunResult
	now := s.cfg.Clock.Now().UTC()

	fan, err := s.cfg.Store.FanOut(ctx, now, s.cfg.MaxAge, fanOutLimit)
	if err != nil {
		return res, err
	}
	res.Events, res.Expired, res.Queued = fan.Events, fan.Expired, fan.Queued

	due, err := s.cfg.Store.Due(ctx, now, s.cfg.BatchSize)
	if err != nil {
		return res, err
	}
	for _, p := range due {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if err := s.deliver(ctx, now, p, &res); err != nil {
			return res, err
		}
	}

	if now.Sub(s.lastPurge) >= purgeEvery {
		s.lastPurge = now
		if _, err := s.cfg.Store.PurgeFinishedBefore(ctx, now.Add(-finishedRetention)); err != nil {
			s.cfg.Logger.WarnContext(ctx, "could not delete old notifications", "code", apperr.CodeOf(err))
		}
	}
	return res, nil
}

// deliver sends one notification and records the outcome. It returns an error
// only when the outcome could not be recorded.
func (s *Service) deliver(ctx context.Context, now time.Time, p Pending, res *RunResult) error {
	store := s.cfg.Store

	if now.Sub(p.EventAt) > s.cfg.MaxAge {
		res.Failed++
		return store.MarkFailed(ctx, p.ID, now, "expired")
	}

	err := s.cfg.Sender.Send(ctx, BuildMessage(p))
	switch {
	case err == nil:
		res.Sent++
		return store.MarkSent(ctx, p.ID, now)

	case push.IsTokenInvalid(err):
		res.TokensRemoved++
		s.cfg.Logger.InfoContext(ctx, "removing a push token the push service no longer accepts", "token", p.TokenID)
		return store.DeleteToken(ctx, p.TokenID)

	case !push.Retryable(err):
		res.Failed++
		s.cfg.Logger.WarnContext(ctx, "notification refused", "notification", p.ID, "code", apperr.CodeOf(err))
		return store.MarkFailed(ctx, p.ID, now, apperr.CodeOf(err))

	case p.Attempts+1 >= s.cfg.MaxAttempts:
		res.Failed++
		s.cfg.Logger.WarnContext(ctx, "notification given up", "notification", p.ID, "code", apperr.CodeOf(err))
		return store.MarkFailed(ctx, p.ID, now, "gave up: "+apperr.CodeOf(err))

	default:
		res.Retried++
		return store.MarkRetry(ctx, p.ID, now.Add(Backoff(p.Attempts)), apperr.CodeOf(err))
	}
}

// Run is RunOnce for the job runner: it logs what happened.
func (s *Service) Run(ctx context.Context) error {
	res, err := s.RunOnce(ctx)
	if res != (RunResult{}) {
		s.cfg.Logger.InfoContext(ctx, "notifications",
			"events", res.Events, "expired", res.Expired, "queued", res.Queued, "sent", res.Sent,
			"retried", res.Retried, "failed", res.Failed, "tokens_removed", res.TokensRemoved)
	}
	return err
}

// Job returns the job that runs the service every interval.
func Job(s *Service, every time.Duration) jobs.Job {
	return jobs.Job{Name: "notifications", Every: every, Timeout: 2 * time.Minute, Run: s.Run}
}
