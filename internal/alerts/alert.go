// Package alerts raises, escalates and clears alerts when a measurement of a
// station crosses its limits.
//
// Every alert belongs to one station, one metric and one direction (below or
// above its limit). There is at most one open alert for that combination; it
// can change severity while it is open. An alert that was cleared stays as
// history, and a new violation creates a new alert.
package alerts

import (
	"context"
	"math"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// Severity says how serious an alert is.
type Severity string

// Severities, from least to most serious.
const SeverityInfo Severity = "info"

// SeverityWarning is a problem that needs attention soon.
const SeverityWarning Severity = "warning"

// SeverityCritical is a problem that needs attention now.
const SeverityCritical Severity = "critical"

// Rank orders severities: info 1, warning 2, critical 3. Anything else is 0.
func (s Severity) Rank() int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarning:
		return 2
	case SeverityCritical:
		return 3
	default:
		return 0
	}
}

// Valid reports whether s is a known severity.
func (s Severity) Valid() bool { return s.Rank() > 0 }

// Direction says on which side of its limit a value is a problem.
type Direction string

// Below means the alert is raised when the value falls below the limit.
const Below Direction = "below"

// Above means the alert is raised when the value rises above the limit.
const Above Direction = "above"

// Valid reports whether d is a known direction.
func (d Direction) Valid() bool { return d == Below || d == Above }

// Kinds of alert events.
const EventRaised = "raised"

// EventEscalated is recorded when an open alert became more serious.
const EventEscalated = "escalated"

// EventDeescalated is recorded when an open alert became less serious.
const EventDeescalated = "deescalated"

// EventCleared is recorded when the value returned to normal.
const EventCleared = "cleared"

// EventAcknowledged is recorded when somebody acknowledged the alert.
const EventAcknowledged = "acknowledged"

// Alert is a raised alert.
type Alert struct {
	ID             string
	Station        stations.StationID
	Device         devices.DeviceID
	Metric         telemetry.Metric
	Direction      Direction
	Severity       Severity
	Value          float64
	Limit          float64
	Simulated      bool
	RaisedAt       time.Time
	UpdatedAt      time.Time
	ClearedAt      time.Time
	AcknowledgedAt time.Time
	AcknowledgedBy string
}

// Open reports whether the alert has not cleared yet.
func (a Alert) Open() bool { return a.ClearedAt.IsZero() }

// NewAlert is what a Store needs to raise an alert.
type NewAlert struct {
	Station   stations.StationID
	Device    devices.DeviceID
	Metric    telemetry.Metric
	Direction Direction
	Severity  Severity
	Value     float64
	Limit     float64
	Simulated bool
	At        time.Time
}

// Validate reports whether the alert can be stored.
func (n NewAlert) Validate() error {
	if n.Station.IsZero() {
		return apperr.New(apperr.KindInvalid, "alert_invalid", "an alert needs a station")
	}
	if err := n.Device.Validate(); err != nil {
		return err
	}
	if n.Metric == "" || len(n.Metric) > 64 {
		return apperr.New(apperr.KindInvalid, "alert_invalid", "an alert needs a metric")
	}
	if !n.Direction.Valid() {
		return apperr.New(apperr.KindInvalid, "alert_invalid", "the direction must be below or above")
	}
	if !n.Severity.Valid() {
		return apperr.New(apperr.KindInvalid, "alert_invalid", "the severity must be info, warning or critical")
	}
	if !finite(n.Value) || !finite(n.Limit) {
		return apperr.New(apperr.KindInvalid, "alert_invalid", "the value and the limit must be finite numbers")
	}
	if n.At.IsZero() {
		return apperr.New(apperr.KindInvalid, "alert_invalid", "an alert needs a time")
	}
	return nil
}

// Event records what happened to an alert. Notifications are built from the
// events of real (not simulated) devices.
type Event struct {
	AlertID   string
	Kind      string
	Severity  Severity
	Value     float64
	Simulated bool
	At        time.Time
}

// Store keeps alerts and their events.
//
// Errors are apperr errors: KindNotFound with code alert_not_found, KindConflict
// with code alert_exists (Raise while an alert is open for that station,
// metric and direction) or alert_cleared (Update of a cleared alert), and
// KindInvalid for malformed input.
//
// The raised_at times of the alerts of one station are strictly increasing:
// Raise moves a time that is not later than the previous alert's forward by a
// microsecond. That makes raised_at usable as a pagination cursor.
type Store interface {
	// FindOpen returns the open alert for the station, metric and direction.
	FindOpen(ctx context.Context, station stations.StationID, metric telemetry.Metric, direction Direction) (Alert, bool, error)

	// Raise creates an alert and records a "raised" event.
	Raise(ctx context.Context, n NewAlert) (Alert, error)

	// Update changes the severity, limit and value of an open alert. It records
	// an "escalated" or "deescalated" event when the severity changed and no
	// event when only the value changed.
	Update(ctx context.Context, id string, severity Severity, limit, value float64, at time.Time) (Alert, error)

	// Clear closes an alert and records a "cleared" event. Clearing a cleared
	// alert changes nothing.
	Clear(ctx context.Context, id string, value float64, at time.Time) (Alert, error)

	// Acknowledge marks an alert of the station as acknowledged by the user and
	// records an "acknowledged" event. Repeating it keeps the first time.
	Acknowledge(ctx context.Context, station stations.StationID, id, by string, at time.Time) (Alert, error)

	// List returns the alerts of a station, newest first, at most limit (1 to
	// 1000). activeOnly leaves out cleared alerts. A non-zero before keeps only
	// alerts raised before that instant.
	List(ctx context.Context, station stations.StationID, activeOnly bool, limit int, before time.Time) ([]Alert, error)
}

// NotFound is the error for an alert that does not exist (or does not belong
// to the station asked about).
func NotFound() error {
	return apperr.New(apperr.KindNotFound, "alert_not_found", "alert not found")
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }
