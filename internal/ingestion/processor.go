package ingestion

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/retry"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

var defaultRetry = retry.Policy{
	MaxAttempts:  5,
	InitialDelay: 100 * time.Millisecond,
	MaxDelay:     5 * time.Second,
	Multiplier:   2,
}

// ProcessorConfig configures a Processor.
type ProcessorConfig struct {
	// Directory is the device registry. Required.
	Directory Directory

	// Store receives the accepted samples. Required.
	Store timeseries.Store

	// Latest is the live state. Nil creates a new empty one.
	Latest *telemetry.LatestStore

	// DeadLetter receives messages that cannot be accepted. Required.
	DeadLetter DeadLetter

	// Clock supplies the receive time. Nil uses the system clock.
	Clock clock.Clock

	// Retry is the backoff used while a dependency is unavailable. A zero
	// value selects 5 attempts from 100 ms to 5 s; the processor repeats
	// such rounds until the dependency answers or the context ends.
	Retry retry.Policy

	// Logger receives operational messages. Nil uses slog.Default().
	Logger *slog.Logger
}

// Stats counts what a Processor has done.
type Stats struct {
	// Received is the number of messages handled.
	Received int64

	// Stored is the number of new records written.
	Stored int64

	// Duplicates is the number of messages whose record was already stored.
	Duplicates int64

	// Rejected is the number of messages that could not be accepted.
	Rejected int64

	// DeadLettered is the number of rejected messages kept in the
	// dead-letter store.
	DeadLettered int64

	// MissingRecords is the number of records detected as missing from
	// gaps in the sequence of a boot.
	MissingRecords int64
}

// Processor accepts telemetry messages.
type Processor struct {
	cfg ProcessorConfig

	received     atomic.Int64
	stored       atomic.Int64
	duplicates   atomic.Int64
	rejected     atomic.Int64
	deadLettered atomic.Int64
	missing      atomic.Int64
}

// NewProcessor creates a Processor.
func NewProcessor(cfg ProcessorConfig) (*Processor, error) {
	if cfg.Directory == nil || cfg.Store == nil || cfg.DeadLetter == nil {
		return nil, apperr.New(apperr.KindInvalid, "ingestion_config_invalid", "directory, store and dead-letter store are required")
	}
	if cfg.Latest == nil {
		cfg.Latest = telemetry.NewLatestStore()
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	if cfg.Retry.MaxAttempts == 0 {
		cfg.Retry = defaultRetry
	}
	if err := cfg.Retry.Validate(); err != nil {
		return nil, err
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Processor{cfg: cfg}, nil
}

// Stats returns the counters.
func (p *Processor) Stats() Stats {
	return Stats{
		Received:       p.received.Load(),
		Stored:         p.stored.Load(),
		Duplicates:     p.duplicates.Load(),
		Rejected:       p.rejected.Load(),
		DeadLettered:   p.deadLettered.Load(),
		MissingRecords: p.missing.Load(),
	}
}

// Latest returns the live state the processor keeps up to date.
func (p *Processor) Latest() *telemetry.LatestStore {
	return p.cfg.Latest
}

// Handle processes one message. It returns nil when the message is dealt with
// (stored, ignored as a duplicate, or moved to the dead-letter store) and the
// caller may acknowledge it. It returns an error when the message must not be
// acknowledged: the context ended while a dependency was unavailable, or the
// dead-letter store could not take the message.
func (p *Processor) Handle(ctx context.Context, topic string, payload []byte) error {
	p.received.Add(1)

	info, err := ParseTelemetryTopic(topic)
	if err != nil {
		return p.reject(ctx, topic, payload, err)
	}
	sample, err := DecodeTelemetry(info.Device, payload, p.cfg.Clock.Now())
	if err != nil {
		return p.reject(ctx, topic, payload, err)
	}

	var device DeviceInfo
	err = p.withRetry(ctx, func(ctx context.Context) error {
		var lookupErr error
		device, lookupErr = p.cfg.Directory.Lookup(ctx, info.Device)
		return lookupErr
	})
	if err != nil {
		return p.fail(ctx, topic, payload, err)
	}
	if device.Revoked {
		return p.reject(ctx, topic, payload, apperr.New(apperr.KindInvalid, "device_revoked", "the device has been revoked"))
	}
	if device.Simulated != sample.Simulated {
		return p.reject(ctx, topic, payload, apperr.New(apperr.KindInvalid, "simulated_flag_mismatch",
			"the simulated flag of the message does not match the device registration"))
	}

	var inserted bool
	err = p.withRetry(ctx, func(ctx context.Context) error {
		var insertErr error
		inserted, insertErr = p.cfg.Store.InsertSample(ctx, sample)
		return insertErr
	})
	if err != nil {
		return p.fail(ctx, topic, payload, err)
	}
	if !inserted {
		p.duplicates.Add(1)
		return nil
	}
	p.stored.Add(1)

	res, err := p.cfg.Latest.Apply(sample)
	if err != nil {
		p.cfg.Logger.WarnContext(ctx, "live state not updated", "error", err)
		return nil
	}
	if res.MissingKnown {
		p.missing.Add(int64(res.Missing))
	}
	return nil
}

// withRetry runs fn, retrying with backoff while it fails with a retryable
// error. It only gives up when the context ends or the error is not
// retryable, so a dependency outage never loses a message.
func (p *Processor) withRetry(ctx context.Context, fn func(context.Context) error) error {
	for {
		err := retry.Do(ctx, p.cfg.Retry, fn)
		if err == nil || !apperr.IsRetryable(err) || ctx.Err() != nil {
			return err
		}
		p.cfg.Logger.WarnContext(ctx, "dependency unavailable, retrying", "code", apperr.CodeOf(err))
	}
}

// fail handles an error that is not a plain validation failure: a cancelled
// context means the message must stay unacknowledged; anything else is
// recorded as a rejection.
func (p *Processor) fail(ctx context.Context, topic string, payload []byte, err error) error {
	if ctx.Err() != nil || apperr.KindOf(err) == apperr.KindCanceled {
		return err
	}
	return p.reject(ctx, topic, payload, err)
}

func (p *Processor) reject(ctx context.Context, topic string, payload []byte, cause error) error {
	p.rejected.Add(1)
	entry := DeadLetterEntry{
		At:      p.cfg.Clock.Now().UTC(),
		Topic:   topic,
		Payload: payload,
		Code:    apperr.CodeOf(cause),
		Reason:  apperr.MessageOf(cause),
	}
	if err := p.cfg.DeadLetter.Put(ctx, entry); err != nil {
		return err
	}
	p.deadLettered.Add(1)
	p.cfg.Logger.WarnContext(ctx, "message rejected", "topic", topic, "code", entry.Code)
	return nil
}
