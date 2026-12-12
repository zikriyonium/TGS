package pgstore

import (
	"testing"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

func fptr(v float64) *float64 { return &v }

func TestOverridesAgainstPostgres(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)

	if got, err := e.store.Overrides(bg, st); err != nil || len(got) != 0 {
		t.Fatalf("Overrides() of a station without any = %v, %v", got, err)
	}

	heat := alerts.Override{Metric: telemetry.MetricTemperatureC, Direction: alerts.Above, Warning: fptr(35), UpdatedAt: base, UpdatedBy: "admin-1"}
	if err := e.store.PutOverride(bg, st, heat); err != nil {
		t.Fatalf("PutOverride() error = %v", err)
	}
	got, err := e.store.Overrides(bg, st)
	if err != nil || len(got) != 1 {
		t.Fatalf("Overrides() = %+v, %v", got, err)
	}
	o := got[0]
	if o.Metric != telemetry.MetricTemperatureC || o.Direction != alerts.Above || o.Disabled || o.Critical != nil ||
		o.Warning == nil || *o.Warning != 35 || o.Hysteresis != nil || !o.UpdatedAt.Equal(base) || o.UpdatedBy != "admin-1" {
		t.Fatalf("stored override = %+v", o)
	}

	heat.Critical, heat.Hysteresis, heat.UpdatedBy = fptr(50), fptr(2), "admin-2"
	if err := e.store.PutOverride(bg, st, heat); err != nil {
		t.Fatalf("replacing an override: %v", err)
	}
	off := alerts.Override{Metric: telemetry.MetricBatteryV, Direction: alerts.Below, Disabled: true, UpdatedAt: base, UpdatedBy: "admin-1"}
	if err := e.store.PutOverride(bg, st, off); err != nil {
		t.Fatal(err)
	}

	got, err = e.store.Overrides(bg, st)
	if err != nil || len(got) != 2 {
		t.Fatalf("Overrides() = %+v, %v", got, err)
	}
	if got[0].Metric != telemetry.MetricBatteryV || !got[0].Disabled {
		t.Fatalf("overrides must be ordered by metric, battery first: %+v", got)
	}
	if h := got[1]; h.Critical == nil || *h.Critical != 50 || *h.Warning != 35 || h.Hysteresis == nil || *h.Hysteresis != 2 || h.UpdatedBy != "admin-2" {
		t.Fatalf("the replaced override = %+v", h)
	}

	other := e.station(t)
	if got, _ := e.store.Overrides(bg, other); len(got) != 0 {
		t.Fatalf("another station must not see them: %+v", got)
	}

	if err := e.store.DeleteOverride(bg, st, telemetry.MetricTemperatureC, alerts.Above); err != nil {
		t.Fatal(err)
	}
	if err := e.store.DeleteOverride(bg, st, telemetry.MetricTemperatureC, alerts.Above); err != nil {
		t.Fatalf("deleting twice must not fail: %v", err)
	}
	if got, _ := e.store.Overrides(bg, st); len(got) != 1 || got[0].Metric != telemetry.MetricBatteryV {
		t.Fatalf("Overrides() after a delete = %+v", got)
	}
}

func TestPutOverrideRefusesBadInput(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)

	nothing := alerts.Override{Metric: telemetry.MetricBatteryV, Direction: alerts.Below, UpdatedAt: base, UpdatedBy: "admin-1"}
	if err := e.store.PutOverride(bg, st, nothing); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Fatalf("an override that sets nothing: %v", err)
	}
	wrongOrder := alerts.Override{Metric: telemetry.MetricBatteryV, Direction: alerts.Below, Critical: fptr(4), Warning: fptr(3), UpdatedAt: base, UpdatedBy: "admin-1"}
	if err := e.store.PutOverride(bg, st, wrongOrder); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Fatalf("limits in the wrong order: %v", err)
	}

	unknown, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ok := alerts.Override{Metric: telemetry.MetricBatteryV, Direction: alerts.Below, Warning: fptr(3.7), UpdatedAt: base, UpdatedBy: "admin-1"}
	if err := e.store.PutOverride(bg, unknown, ok); apperr.CodeOf(err) != "station_not_found" || apperr.KindOf(err) != apperr.KindNotFound {
		t.Fatalf("an unknown station: %v", err)
	}
}
