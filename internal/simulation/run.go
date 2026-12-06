package simulation

import (
	"slices"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// RebootDuration is how long a station is down while it reboots.
const RebootDuration = 20 * time.Second

// ClockSyncDelay is how long after coming online a rebooted station needs to
// synchronise its clock.
const ClockSyncDelay = 30 * time.Second

const defaultDrainInterval = 100 * time.Millisecond

// Delivery is one message arriving at the backend.
type Delivery struct {
	Sample    telemetry.Sample
	ArrivesAt time.Time
	Gateway   string
	Duplicate bool
	Buffered  bool
}

// Result is the outcome of a simulation run.
type Result struct {
	// Deliveries are all messages that arrive, ordered by arrival time.
	// Sample.ReceivedAt equals ArrivesAt.
	Deliveries []Delivery

	// Generated counts the samples each station produced (a station that is
	// rebooting produces none).
	Generated map[devices.DeviceID]int

	// Undelivered counts samples still in a station's backlog when the
	// scenario ends because its outage lasts longer than the scenario.
	Undelivered int
}

// Run executes the scenario. The result depends only on the scenario.
func Run(sc Scenario) (Result, error) {
	if err := sc.Validate(); err != nil {
		return Result{}, err
	}

	gatewayOf := make(map[devices.DeviceID]GatewayConfig)
	for _, gw := range sc.Gateways {
		for _, member := range gw.Members {
			gatewayOf[member] = gw
		}
	}

	res := Result{Generated: make(map[devices.DeviceID]int)}
	for _, st := range sc.Stations {
		gw, behindGateway := gatewayOf[st.Device]
		out := runStation(sc, st, gw, behindGateway)
		res.Deliveries = append(res.Deliveries, out.deliveries...)
		res.Generated[st.Device] = out.generated
		res.Undelivered += out.undelivered
	}
	slices.SortStableFunc(res.Deliveries, compareDeliveries)
	return res, nil
}

func compareDeliveries(a, b Delivery) int {
	if c := a.ArrivesAt.Compare(b.ArrivesAt); c != 0 {
		return c
	}
	if a.Sample.Key.Device != b.Sample.Key.Device {
		return strings.Compare(string(a.Sample.Key.Device), string(b.Sample.Key.Device))
	}
	if c, _ := a.Sample.Key.Compare(b.Sample.Key); c != 0 {
		return c
	}
	switch {
	case a.Duplicate == b.Duplicate:
		return 0
	case !a.Duplicate:
		return -1
	default:
		return 1
	}
}

type stationRun struct {
	deliveries  []Delivery
	generated   int
	undelivered int
}

func runStation(sc Scenario, cfg StationConfig, gw GatewayConfig, behindGateway bool) stationRun {
	seed := sc.Seed ^ fnv64(string(cfg.Device))
	rng := NewRand(seed)
	env := NewEnvironment(seed, cfg.Env)
	end := sc.Start.Add(sc.Duration)

	offline := slices.Clone(cfg.Offline)
	gatewayID := ""
	if behindGateway {
		offline = append(offline, gw.Offline...)
		gatewayID = gw.ID
	}

	reboots := slices.Clone(cfg.Reboots)
	slices.SortFunc(reboots, func(a, b time.Time) int { return a.Compare(b) })
	changes := slices.Clone(cfg.Calibration)
	slices.SortFunc(changes, func(a, b CalibrationChange) int { return a.At.Compare(b.At) })

	drain := cfg.Net.DrainInterval
	if drain <= 0 {
		drain = defaultDrainInterval
	}

	var out stationRun
	boot := uint32(1)
	var seq uint64
	bootStart := sc.Start
	lastSync := sc.Start
	synced := true
	var syncAt, downUntil time.Time
	nextReboot := 0
	drained := make(map[int64]int)

	for k := 0; ; k++ {
		t := sc.Start.Add(time.Duration(k) * sc.Interval)
		if !t.Before(end) {
			break
		}

		for nextReboot < len(reboots) && !reboots[nextReboot].After(t) {
			boot++
			seq = 0
			bootStart = reboots[nextReboot]
			downUntil = bootStart.Add(RebootDuration)
			syncAt = nextOnline(offline, downUntil).Add(ClockSyncDelay)
			synced = false
			nextReboot++
		}
		if t.Before(downUntil) {
			continue
		}
		if !synced && !t.Before(syncAt) {
			synced = true
			lastSync = syncAt
		}

		// Always draw the same random values, so a change in one part of a
		// scenario does not shift the randomness of the rest.
		jitter := rng.Duration(cfg.Net.Jitter)
		delayed := rng.Chance(cfg.Net.ExtraDelayProb)
		duplicated := rng.Chance(cfg.Net.DuplicateProb)
		dupDelay := rng.Duration(cfg.Net.DuplicateDelay)

		var deviceTime time.Time
		if synced {
			skew := time.Duration(cfg.ClockDriftPPM * 1e-6 * float64(t.Sub(lastSync)))
			deviceTime = t.Add(cfg.ClockOffset + skew)
		} else {
			deviceTime = time.Unix(0, 0).UTC().Add(t.Sub(bootStart))
		}

		faultedNow := func(m telemetry.Metric) bool {
			for _, f := range cfg.Faults {
				if f.Metric == m && f.Window.Contains(t) {
					return true
				}
			}
			return false
		}
		tempFault := faultedNow(telemetry.MetricTemperatureC)
		humidityFault := faultedNow(telemetry.MetricHumidityPct)

		values := make(map[telemetry.Metric]float64, 7)
		var faulted map[telemetry.Metric]bool
		for m, v := range env.At(t, sc.Interval) {
			isFault := faultedNow(m) || (m == telemetry.MetricDewPointC && (tempFault || humidityFault))
			if isFault {
				if faulted == nil {
					faulted = make(map[telemetry.Metric]bool)
				}
				faulted[m] = true
				continue
			}
			values[m] = v
		}

		seq++
		var s telemetry.Sample
		s.Key = telemetry.RecordKey{Device: cfg.Device, Boot: boot, Seq: seq}
		s.DeviceTime = deviceTime.UTC()
		s.ClockSynced = synced
		s.CalibrationVersion = calibrationAt(cfg.InitialCalibration, changes, t)
		s.Simulated = true
		s.Values = values
		s.Faulted = faulted
		out.generated++

		latency := cfg.Net.Latency + jitter
		if delayed {
			latency += cfg.Net.ExtraDelay
		}

		buffered := inAny(offline, t)
		arrival := t.Add(latency)
		if buffered {
			reconnect := nextOnline(offline, t)
			if !reconnect.Before(end) {
				out.undelivered++
				continue
			}
			key := reconnect.UnixNano()
			arrival = reconnect.Add(time.Duration(drained[key])*drain + latency)
			drained[key]++
		}
		arrival = arrival.UTC()

		s.ReceivedAt = arrival
		out.deliveries = append(out.deliveries, Delivery{Sample: s, ArrivesAt: arrival, Gateway: gatewayID, Buffered: buffered})

		if duplicated {
			dup := s.Clone()
			dupArrival := arrival.Add(time.Millisecond + dupDelay)
			dup.ReceivedAt = dupArrival
			out.deliveries = append(out.deliveries, Delivery{Sample: dup, ArrivesAt: dupArrival, Gateway: gatewayID, Duplicate: true, Buffered: buffered})
		}
	}
	return out
}

func inAny(windows []Window, t time.Time) bool {
	for _, w := range windows {
		if w.Contains(t) {
			return true
		}
	}
	return false
}

// nextOnline returns the first instant at or after t that is outside every
// window, following chains of overlapping or adjacent windows.
func nextOnline(windows []Window, t time.Time) time.Time {
	for i := 0; i <= len(windows); i++ {
		moved := false
		for _, w := range windows {
			if w.Contains(t) {
				t = w.To
				moved = true
			}
		}
		if !moved {
			return t
		}
	}
	return t
}

func calibrationAt(initial uint32, sorted []CalibrationChange, t time.Time) uint32 {
	version := initial
	for _, c := range sorted {
		if !t.Before(c.At) {
			version = c.Version
		}
	}
	return version
}
