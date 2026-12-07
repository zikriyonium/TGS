package api

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

// StationScope says which stations a caller may list: all of them, or only
// the ones named.
type StationScope struct {
	All bool
	IDs []stations.StationID
}

// Reader gives the handlers read access to stations and telemetry.
//
// Errors are apperr errors. GetStation returns KindNotFound with code
// station_not_found. LatestSample returns KindNotFound with code
// reading_not_found when the station has not reported (or its data is older
// than the raw retention window).
type Reader interface {
	// ListStations returns the stations in scope whose code is greater than
	// afterCode, ordered by code, at most limit of them.
	ListStations(ctx context.Context, scope StationScope, afterCode string, limit int) ([]stations.Station, error)

	GetStation(ctx context.Context, id stations.StationID) (stations.Station, error)

	// LatestSample returns the newest record (by boot counter and sequence)
	// of the device currently serving the station.
	LatestSample(ctx context.Context, id stations.StationID) (telemetry.Sample, error)

	// Completeness24h returns the share of expected samples received in the
	// 24 hours before now, from the hourly aggregates. ok is false when
	// there are no aggregates.
	Completeness24h(ctx context.Context, id stations.StationID, now time.Time) (value float64, ok bool, err error)

	// History returns the aggregates of the station with a window start in
	// [from, to), oldest first, at most limit of them.
	History(ctx context.Context, id stations.StationID, g timeseries.Granularity, from, to time.Time, limit int) ([]telemetry.Aggregate, error)
}

// PushRegistration is a stored push notification token.
type PushRegistration struct {
	ID        string
	CreatedAt time.Time
}

// PushTokens stores the FCM tokens of the apps.
//
// Register is idempotent: the same token of the same user returns the
// existing registration. A token that belongs to another user is moved to
// this user. A user may hold at most 20 tokens (KindInvalid otherwise).
// Delete returns KindNotFound with code push_token_not_found when the token
// does not exist or belongs to someone else.
type PushTokens interface {
	Register(ctx context.Context, subject, token, platform string) (PushRegistration, error)
	Delete(ctx context.Context, subject, id string) error
}

// Alert is a raised alert of a station.
type Alert struct {
	// ID is the alert's unique ID (a UUID).
	ID string

	// StationID is the station the alert belongs to.
	StationID string

	// Metric is the quantity that crossed its limit.
	Metric telemetry.Metric

	// Value is the measured value and Limit the limit it crossed.
	Value float64

	Limit float64

	// Severity is info, warning or critical.
	Severity string

	// RaisedAt is when the alert was raised; ClearedAt and AcknowledgedAt are
	// nil while it is open and unacknowledged.
	RaisedAt time.Time

	ClearedAt *time.Time

	AcknowledgedAt *time.Time
}

// AlertSource lists alerts. The alert engine implements it; until it exists
// NoAlerts is used.
type AlertSource interface {
	// List returns the alerts of a station, newest first, at most limit of
	// them. A non-zero before keeps only alerts raised before that instant.
	List(ctx context.Context, id stations.StationID, activeOnly bool, limit int, before time.Time) ([]Alert, error)
}

// NoAlerts is the AlertSource used while there is no alert engine: there are
// never any alerts.
type NoAlerts struct{}

var _ AlertSource = NoAlerts{}

// List returns no alerts.
func (NoAlerts) List(context.Context, stations.StationID, bool, int, time.Time) ([]Alert, error) {
	return nil, nil
}
