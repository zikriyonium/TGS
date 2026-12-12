// Package notify turns alert events into push notifications.
//
// An alert event that is "raised" or "escalated" is sent to every device of the
// farmers and station admins of that station. Every (event, device) pair is
// its own notification with its own retries, so one phone failing never makes
// another phone receive a message twice. Events of simulated devices, events
// older than MaxAge and the other kinds of events (cleared, de-escalated,
// acknowledged) send nothing.
package notify

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// Statuses of a notification.
const StatusPending = "pending"

// StatusSent means the push service accepted the message.
const StatusSent = "sent"

// StatusFailed means the notification will not be tried again.
const StatusFailed = "failed"

// Pending is a notification that is due, with everything needed to word it.
type Pending struct {
	ID          int64
	Token       string
	TokenID     string
	Attempts    int
	EventKind   string
	EventAt     time.Time
	AlertID     string
	StationID   string
	StationName string
	Metric      telemetry.Metric
	Direction   alerts.Direction
	Severity    alerts.Severity
	Value       float64
}

// FanOutResult says what one fan-out did.
type FanOutResult struct {
	// Events is the number of alert events that were processed.
	Events int

	// Expired is how many of them were too old to notify anyone.
	Expired int

	// Queued is the number of notifications that were created.
	Queued int
}

// Store keeps notifications.
type Store interface {
	// FanOut processes up to limit alert events that have not been processed.
	// Simulated events are never processed. An event that is older than maxAge
	// at now, or of a kind that sends nothing, is marked processed without
	// notifications. Any other event creates one notification, due at now, for
	// every device of an active farmer or station admin of the alert's
	// station.
	FanOut(ctx context.Context, now time.Time, maxAge time.Duration, limit int) (FanOutResult, error)

	// Due returns up to limit pending notifications that are due at now,
	// oldest first.
	Due(ctx context.Context, now time.Time, limit int) ([]Pending, error)

	// MarkSent records that the push service accepted the notification.
	MarkSent(ctx context.Context, id int64, at time.Time) error

	// MarkRetry counts a failed attempt and schedules the next one.
	MarkRetry(ctx context.Context, id int64, nextAttempt time.Time, reason string) error

	// MarkFailed counts a failed attempt and gives up on the notification.
	MarkFailed(ctx context.Context, id int64, at time.Time, reason string) error

	// DeleteToken removes a push token that the push service no longer accepts,
	// together with its notifications.
	DeleteToken(ctx context.Context, tokenID string) error

	// PurgeFinishedBefore deletes sent and failed notifications that finished
	// before the given time and returns how many there were.
	PurgeFinishedBefore(ctx context.Context, before time.Time) (int, error)
}

// Notifies reports whether an event of this kind sends a notification.
func Notifies(kind string) bool {
	return kind == alerts.EventRaised || kind == alerts.EventEscalated
}
