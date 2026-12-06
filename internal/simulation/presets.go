package simulation

import (
	"fmt"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// DeviceIDFor returns the ID of the n-th virtual board, for example
// ESP32-S3-SIM-000001.
func DeviceIDFor(n int) devices.DeviceID {
	return devices.DeviceID(fmt.Sprintf("ESP32-S3-SIM-%06d", n))
}

// Baseline is a healthy fleet: no outages, no faults, only a little network
// jitter.
func Baseline(start time.Time, stations int, duration, interval time.Duration, seed uint64) Scenario {
	sc := Scenario{Name: "baseline", Seed: seed, Start: start, Duration: duration, Interval: interval}
	for i := 1; i <= stations; i++ {
		sc.Stations = append(sc.Stations, StationConfig{
			Device: DeviceIDFor(i), Env: DefaultEnv(), InitialCalibration: 1,
			Net: Network{Latency: 200 * time.Millisecond, Jitter: 300 * time.Millisecond},
		})
	}
	return sc
}

// Chaos is a baseline with trouble added to the first stations: an outage, a
// reboot, a sensor fault with clock drift, a lossy network (duplicates and
// out-of-order delivery) and, with six or more stations, a gateway outage.
func Chaos(start time.Time, stations int, duration, interval time.Duration, seed uint64) Scenario {
	sc := Baseline(start, stations, duration, interval, seed)
	sc.Name = "chaos"

	if len(sc.Stations) > 0 {
		from := start.Add(duration / 4)
		sc.Stations[0].Offline = []Window{{From: from, To: from.Add(duration / 10)}}
	}
	if len(sc.Stations) > 1 {
		sc.Stations[1].Reboots = []time.Time{start.Add(duration / 2)}
	}
	if len(sc.Stations) > 2 {
		from := start.Add(duration / 3)
		sc.Stations[2].Faults = []SensorFault{{
			Metric: telemetry.MetricSoilMoisturePct,
			Window: Window{From: from, To: from.Add(duration / 10)},
		}}
		sc.Stations[2].ClockDriftPPM = 500
	}
	if len(sc.Stations) > 3 {
		sc.Stations[3].Net = Network{
			Latency: 200 * time.Millisecond, Jitter: 300 * time.Millisecond,
			DuplicateProb: 0.2, DuplicateDelay: 3 * time.Second,
			ExtraDelayProb: 0.1, ExtraDelay: 2 * interval,
		}
	}
	if len(sc.Stations) >= 6 {
		from := start.Add(2 * duration / 3)
		sc.Gateways = []GatewayConfig{{
			ID:      "GW-001",
			Offline: []Window{{From: from, To: from.Add(duration / 10)}},
			Members: []devices.DeviceID{DeviceIDFor(5), DeviceIDFor(6)},
		}}
	}
	return sc
}
