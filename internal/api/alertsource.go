package api

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

// AlertAcker lets callers acknowledge alerts. An AlertSource that also
// implements it enables the acknowledge endpoint; otherwise that endpoint
// answers 404.
//
// Acknowledge returns KindNotFound with code alert_not_found when the alert
// does not exist or belongs to another station. Repeating it keeps the first
// acknowledgement.
type AlertAcker interface {
	Acknowledge(ctx context.Context, id stations.StationID, alertID, by string) (Alert, error)
}

// AlertsFromStore serves the API's alerts from an alerts.Store.
type AlertsFromStore struct {
	store alerts.Store
	clk   clock.Clock
}

var (
	_ AlertSource = (*AlertsFromStore)(nil)
	_ AlertAcker  = (*AlertsFromStore)(nil)
)

// NewAlertsFromStore creates an AlertsFromStore. A nil clk uses the system
// clock.
func NewAlertsFromStore(store alerts.Store, clk clock.Clock) *AlertsFromStore {
	if clk == nil {
		clk = clock.System{}
	}
	return &AlertsFromStore{store: store, clk: clk}
}

func toAPIAlert(a alerts.Alert) Alert {
	out := Alert{
		ID:        a.ID,
		StationID: a.Station.String(),
		Metric:    a.Metric,
		Value:     a.Value,
		Limit:     a.Limit,
		Severity:  string(a.Severity),
		RaisedAt:  a.RaisedAt,
	}
	if !a.ClearedAt.IsZero() {
		t := a.ClearedAt
		out.ClearedAt = &t
	}
	if !a.AcknowledgedAt.IsZero() {
		t := a.AcknowledgedAt
		out.AcknowledgedAt = &t
	}
	return out
}

// List implements AlertSource.
func (a *AlertsFromStore) List(ctx context.Context, id stations.StationID, activeOnly bool, limit int, before time.Time) ([]Alert, error) {
	rows, err := a.store.List(ctx, id, activeOnly, limit, before)
	if err != nil {
		return nil, err
	}
	out := make([]Alert, 0, len(rows))
	for _, r := range rows {
		out = append(out, toAPIAlert(r))
	}
	return out, nil
}

// Acknowledge implements AlertAcker.
func (a *AlertsFromStore) Acknowledge(ctx context.Context, id stations.StationID, alertID, by string) (Alert, error) {
	row, err := a.store.Acknowledge(ctx, id, alertID, by, a.clk.Now())
	if err != nil {
		return Alert{}, err
	}
	return toAPIAlert(row), nil
}

var _ AlertAcker = NoAlerts{}

// Acknowledge implements AlertAcker: with no alert engine there is nothing to
// acknowledge.
func (NoAlerts) Acknowledge(context.Context, stations.StationID, string, string) (Alert, error) {
	return Alert{}, apperr.New(apperr.KindNotFound, "alert_not_found", "alert not found")
}

var _ AlertAcker = (*MemoryAlerts)(nil)

// Acknowledge implements AlertAcker.
func (m *MemoryAlerts) Acknowledge(_ context.Context, id stations.StationID, alertID, _ string) (Alert, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range m.items {
		if m.items[i].ID != alertID || m.items[i].StationID != id.String() {
			continue
		}
		if m.items[i].AcknowledgedAt == nil {
			now := time.Now().UTC()
			m.items[i].AcknowledgedAt = &now
		}
		return m.items[i], nil
	}
	return Alert{}, apperr.New(apperr.KindNotFound, "alert_not_found", "alert not found")
}
