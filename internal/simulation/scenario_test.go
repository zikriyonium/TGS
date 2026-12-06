package simulation

import (
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

func TestScenarioValidation(t *testing.T) {
	valid := func() Scenario { return oneStation(station(1), time.Hour, time.Minute) }
	if err := valid().Validate(); err != nil {
		t.Fatalf("a valid scenario was rejected: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(sc *Scenario)
	}{
		{"empty name", func(sc *Scenario) { sc.Name = " " }},
		{"no start time", func(sc *Scenario) { sc.Start = time.Time{} }},
		{"interval too short", func(sc *Scenario) { sc.Interval = 500 * time.Millisecond }},
		{"zero duration", func(sc *Scenario) { sc.Duration = 0 }},
		{"duration too long", func(sc *Scenario) { sc.Duration = 32 * 24 * time.Hour }},
		{"no stations", func(sc *Scenario) { sc.Stations = nil }},
		{"too many samples", func(sc *Scenario) {
			sc.Duration = 31 * 24 * time.Hour
			sc.Interval = time.Second
		}},
		{"duplicate station", func(sc *Scenario) { sc.Stations = append(sc.Stations, sc.Stations[0]) }},
		{"invalid device ID", func(sc *Scenario) { sc.Stations[0].Device = "bad" }},
		{"empty offline window", func(sc *Scenario) {
			sc.Stations[0].Offline = []Window{{From: at(time.Minute), To: at(time.Minute)}}
		}},
		{"reboot before the start", func(sc *Scenario) {
			sc.Stations[0].Reboots = []time.Time{at(-time.Minute)}
		}},
		{"reboot at the end", func(sc *Scenario) {
			sc.Stations[0].Reboots = []time.Time{at(time.Hour)}
		}},
		{"fault for an unknown metric", func(sc *Scenario) {
			sc.Stations[0].Faults = []SensorFault{{Metric: "wind_kmh", Window: Window{From: at(0), To: at(time.Minute)}}}
		}},
		{"fault with an empty window", func(sc *Scenario) {
			sc.Stations[0].Faults = []SensorFault{{Metric: telemetry.MetricRainMM, Window: Window{From: at(time.Minute), To: at(0)}}}
		}},
		{"probability above one", func(sc *Scenario) { sc.Stations[0].Net.DuplicateProb = 1.5 }},
		{"negative latency", func(sc *Scenario) { sc.Stations[0].Net.Latency = -time.Second }},
		{"clock drift out of range", func(sc *Scenario) { sc.Stations[0].ClockDriftPPM = 1e6 }},
		{"rain chance above one", func(sc *Scenario) { sc.Stations[0].Env.RainChance = 2 }},
		{"temperature out of range", func(sc *Scenario) { sc.Stations[0].Env.MeanTempC = 100 }},
		{"gateway with an unknown member", func(sc *Scenario) {
			sc.Gateways = []GatewayConfig{{ID: "GW-1", Members: []devices.DeviceID{DeviceIDFor(99)}}}
		}},
		{"gateway without an ID", func(sc *Scenario) {
			sc.Gateways = []GatewayConfig{{ID: " ", Members: []devices.DeviceID{DeviceIDFor(1)}}}
		}},
		{"gateway with an invalid window", func(sc *Scenario) {
			sc.Gateways = []GatewayConfig{{ID: "GW-1", Offline: []Window{{From: at(time.Minute), To: at(0)}}}}
		}},
		{"station behind two gateways", func(sc *Scenario) {
			sc.Gateways = []GatewayConfig{
				{ID: "GW-1", Members: []devices.DeviceID{DeviceIDFor(1)}},
				{ID: "GW-2", Members: []devices.DeviceID{DeviceIDFor(1)}},
			}
		}},
	}
	for _, tt := range tests {
		sc := valid()
		tt.mutate(&sc)
		if err := sc.Validate(); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: Validate() = %v, want invalid", tt.name, err)
		}
	}
}

func TestDeviceIDForIsValid(t *testing.T) {
	for _, n := range []int{1, 42, 999999} {
		if err := DeviceIDFor(n).Validate(); err != nil {
			t.Errorf("DeviceIDFor(%d) = %q is not a valid device ID: %v", n, DeviceIDFor(n), err)
		}
	}
	if DeviceIDFor(1) == DeviceIDFor(2) {
		t.Fatal("different numbers must give different IDs")
	}
}

func TestPresetsAreValid(t *testing.T) {
	if err := Baseline(testStart, 8, time.Hour, time.Minute, 1).Validate(); err != nil {
		t.Errorf("Baseline is invalid: %v", err)
	}
	if err := Chaos(testStart, 8, time.Hour, time.Minute, 1).Validate(); err != nil {
		t.Errorf("Chaos is invalid: %v", err)
	}
	if err := Chaos(testStart, 2, time.Hour, time.Minute, 1).Validate(); err != nil {
		t.Errorf("Chaos with few stations is invalid: %v", err)
	}
}

func TestChaosExercisesEveryFeature(t *testing.T) {
	res := mustRun(t, Chaos(testStart, 8, 2*time.Hour, time.Minute, 3))
	s := Summarize(res)

	if s.Buffered == 0 || s.Duplicates == 0 || s.Faulted == 0 {
		t.Fatalf("the chaos scenario should produce backlog, duplicates and faults: %+v", s)
	}
	if s.Undelivered != 0 {
		t.Fatalf("every outage ends before the scenario does, got %d undelivered", s.Undelivered)
	}

	rebooted := false
	gatewayUsed := false
	for _, d := range res.Deliveries {
		if d.Sample.Key.Boot == 2 {
			rebooted = true
		}
		if d.Gateway == "GW-001" {
			gatewayUsed = true
		}
	}
	if !rebooted {
		t.Error("one station should have rebooted")
	}
	if !gatewayUsed {
		t.Error("two stations should be behind the gateway")
	}
}
