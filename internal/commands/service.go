package commands

import (
	"context"
	"log/slog"
	"time"

	"github.com/zikriyonium/TGS/internal/jobs"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

// MinTTL and MaxTTL bound how long a command may wait for an answer.
const MinTTL = 30 * time.Second

// MaxTTL is the longest time a command may wait.
const MaxTTL = 24 * time.Hour

const dispatchBatch = 200

const retention = 30 * 24 * time.Hour

// Publisher sends a message to the broker. *mqttx.Client satisfies it.
type Publisher interface {
	Publish(ctx context.Context, topic string, qos byte, payload []byte) error
}

// Config configures a Service.
type Config struct {
	// Store keeps the commands. Required.
	Store Store

	// Stations tells which device a station has. Required.
	Stations stations.Repository

	// Publisher sends the commands. Needed only by Dispatch, so the API,
	// which only creates and reads commands, can leave it nil.
	Publisher Publisher

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// Logger receives audit and warning messages. Nil uses slog.Default().
	Logger *slog.Logger

	// RetryInterval is how long to wait for an answer before sending a command
	// again. Zero selects 30 seconds.
	RetryInterval time.Duration

	// MaxAttempts is how often a command is sent before it is given up.
	// Zero selects 5.
	MaxAttempts int

	// DefaultTTL is how long a command waits when the caller gives no time.
	// Zero selects 1 hour.
	DefaultTTL time.Duration

	// MaxOpenPerDevice is how many open commands a device may have. Zero
	// selects 20.
	MaxOpenPerDevice int
}

// Service issues commands, sends them and handles the answers.
type Service struct {
	cfg Config
}

// NewService creates a Service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.Stations == nil {
		return nil, apperr.New(apperr.KindInvalid, "commands_config_invalid", "a store and a station repository are required")
	}
	if cfg.RetryInterval < 0 || cfg.MaxAttempts < 0 || cfg.DefaultTTL < 0 || cfg.MaxOpenPerDevice < 0 {
		return nil, apperr.New(apperr.KindInvalid, "commands_config_invalid", "the retry interval, attempts, time to live and queue size must not be negative")
	}
	if cfg.RetryInterval == 0 {
		cfg.RetryInterval = 30 * time.Second
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = 5
	}
	if cfg.DefaultTTL == 0 {
		cfg.DefaultTTL = time.Hour
	}
	if cfg.DefaultTTL < MinTTL || cfg.DefaultTTL > MaxTTL {
		return nil, apperr.New(apperr.KindInvalid, "commands_config_invalid", "the default time to live must be from 30 seconds to 24 hours")
	}
	if cfg.MaxOpenPerDevice == 0 {
		cfg.MaxOpenPerDevice = 20
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Service{cfg: cfg}, nil
}

func checkActor(actor string) error {
	if actor == "" || len(actor) > 255 {
		return apperr.New(apperr.KindInvalid, "actor_invalid", "the person issuing the command must be identified")
	}
	return nil
}

// Issue creates a command for the device the station has now. A zero ttl
// selects the default; the allowed range is 30 seconds to 24 hours.
func (s *Service) Issue(ctx context.Context, actor string, station stations.StationID, t Type, params map[string]any, ttl time.Duration) (Command, error) {
	if err := checkActor(actor); err != nil {
		return Command{}, err
	}
	normal, err := ValidateParams(t, params)
	if err != nil {
		return Command{}, err
	}
	if ttl == 0 {
		ttl = s.cfg.DefaultTTL
	}
	if ttl < MinTTL || ttl > MaxTTL {
		return Command{}, apperr.New(apperr.KindInvalid, "command_ttl_invalid", "a command must wait for 30 seconds to 24 hours")
	}

	bindings, err := s.cfg.Stations.Bindings(ctx, station)
	if err != nil {
		return Command{}, err
	}
	var device = bindings
	_ = device
	current := ""
	for i := len(bindings) - 1; i >= 0; i-- {
		if bindings[i].To.IsZero() {
			current = string(bindings[i].DeviceID)
			break
		}
	}
	if current == "" {
		return Command{}, apperr.New(apperr.KindConflict, "station_has_no_device", "this station has no device to send the command to")
	}

	now := s.cfg.Clock.Now().UTC()
	c, err := s.cfg.Store.Create(ctx, NewCommand{
		Device:  devicesID(current),
		Station: station,
		Type:    t,
		Params:  normal,
		By:      actor,
		At:      now,
		Expires: now.Add(ttl),
		MaxOpen: s.cfg.MaxOpenPerDevice,
	})
	if err != nil {
		return Command{}, err
	}
	s.cfg.Logger.InfoContext(ctx, "audit", "action", "command_issued", "actor", actor,
		"station", station.String(), "device", string(c.Device), "command", c.ID, "type", string(t))
	return c, nil
}

// Get returns a command of the station.
func (s *Service) Get(ctx context.Context, station stations.StationID, id string) (Command, error) {
	if !ValidID(id) {
		return Command{}, NotFound()
	}
	return s.cfg.Store.Get(ctx, station, id)
}

// List returns the commands of a station, newest first.
func (s *Service) List(ctx context.Context, station stations.StationID, beforeRowID int64, limit int) ([]Command, error) {
	return s.cfg.Store.List(ctx, station, beforeRowID, limit)
}

// Cancel withdraws a command that is still open. The device may already have
// received it; cancelling only stops further attempts.
func (s *Service) Cancel(ctx context.Context, actor string, station stations.StationID, id string) (Command, error) {
	if err := checkActor(actor); err != nil {
		return Command{}, err
	}
	if !ValidID(id) {
		return Command{}, NotFound()
	}
	c, err := s.cfg.Store.Cancel(ctx, station, id, actor, s.cfg.Clock.Now().UTC())
	if err != nil {
		return Command{}, err
	}
	s.cfg.Logger.InfoContext(ctx, "audit", "action", "command_cancelled", "actor", actor, "station", station.String(), "command", id)
	return c, nil
}

// DispatchResult says what one dispatch did.
type DispatchResult struct {
	Sent    int
	Resent  int
	Expired int
	Failed  int
	Errors  int
}

// Dispatch expires the commands that ran out of time and sends the ones that
// are due: new commands, and commands that were sent before but were not
// answered within RetryInterval. A command that has been sent MaxAttempts
// times without an answer fails. If the broker cannot be reached the command
// stays as it is and is tried again at the next dispatch.
func (s *Service) Dispatch(ctx context.Context) (DispatchResult, error) {
	var res DispatchResult
	if s.cfg.Publisher == nil {
		return res, apperr.New(apperr.KindInvalid, "commands_config_invalid", "a publisher is required to send commands")
	}
	now := s.cfg.Clock.Now().UTC()

	expired, err := s.cfg.Store.ExpireDue(ctx, now)
	if err != nil {
		return res, err
	}
	res.Expired = expired

	due, err := s.cfg.Store.Due(ctx, now, dispatchBatch)
	if err != nil {
		return res, err
	}
	for _, c := range due {
		if err := ctx.Err(); err != nil {
			return res, err
		}

		if c.Attempts >= s.cfg.MaxAttempts {
			res.Failed++
			if err := s.cfg.Store.MarkFailed(ctx, c.ID, now, "no acknowledgement"); err != nil {
				return res, err
			}
			continue
		}
		payload, err := Encode(c)
		if err != nil {
			res.Failed++
			if err := s.cfg.Store.MarkFailed(ctx, c.ID, now, "the command could not be encoded"); err != nil {
				return res, err
			}
			continue
		}
		if err := s.cfg.Publisher.Publish(ctx, Topic(c.Device), 1, payload); err != nil {
			res.Errors++
			s.cfg.Logger.WarnContext(ctx, "could not publish a command", "command", c.ID, "code", apperr.CodeOf(err))
			continue
		}
		if err := s.cfg.Store.MarkSent(ctx, c.ID, now, now.Add(s.cfg.RetryInterval)); err != nil {
			return res, err
		}
		if c.Attempts == 0 {
			res.Sent++
		} else {
			res.Resent++
		}
	}
	return res, nil
}

// Run is Dispatch for the job runner: it logs what happened and deletes
// finished commands after 30 days.
func (s *Service) Run(ctx context.Context) error {
	res, err := s.Dispatch(ctx)
	if res != (DispatchResult{}) {
		s.cfg.Logger.InfoContext(ctx, "commands", "sent", res.Sent, "resent", res.Resent,
			"expired", res.Expired, "failed", res.Failed, "errors", res.Errors)
	}
	if err != nil {
		return err
	}
	if _, err := s.cfg.Store.PurgeFinishedBefore(ctx, s.cfg.Clock.Now().Add(-retention)); err != nil {
		s.cfg.Logger.WarnContext(ctx, "could not delete old commands", "code", apperr.CodeOf(err))
	}
	return nil
}

// HandleAck handles a message on the acknowledgement topic. It is an MQTT
// handler: returning nil acknowledges the message. Messages that cannot be
// used (a bad topic or payload, an unknown command, a command of another
// device) are logged and acknowledged, since receiving them again would not
// help; only a failure of the store is returned, so the message is delivered
// again.
func (s *Service) HandleAck(ctx context.Context, topic string, payload []byte) error {
	device, err := ParseAckTopic(topic)
	if err != nil {
		s.cfg.Logger.WarnContext(ctx, "acknowledgement ignored", "topic", topic, "code", apperr.CodeOf(err))
		return nil
	}
	ack, err := DecodeAck(payload)
	if err != nil {
		s.cfg.Logger.WarnContext(ctx, "acknowledgement ignored", "device", string(device), "code", apperr.CodeOf(err))
		return nil
	}

	c, applied, err := s.cfg.Store.Ack(ctx, device, ack, s.cfg.Clock.Now().UTC())
	switch {
	case apperr.CodeOf(err) == "command_not_found":
		s.cfg.Logger.WarnContext(ctx, "acknowledgement for an unknown command", "device", string(device), "command", ack.ID)
		return nil
	case err != nil:
		return err
	case applied:
		s.cfg.Logger.InfoContext(ctx, "audit", "action", "command_answered", "device", string(device),
			"command", c.ID, "status", string(c.Status))
	}
	return nil
}

// Job returns the job that sends the commands every interval.
func Job(s *Service, every time.Duration) jobs.Job {
	return jobs.Job{Name: "commands", Every: every, Timeout: 30 * time.Second, Run: s.Run}
}
