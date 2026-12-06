package simulation

import (
	"fmt"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

const maxStations = 5000

const maxSamplesPerStation = 200000

const maxTotalSamples = 2000000

const maxScenarioDuration = 31 * 24 * time.Hour

const maxDriftPPM = 100000

// Window is a half-open time range [From, To).
type Window struct {
	From time.Time
	To   time.Time
}

// Contains reports whether t is inside the window.
func (w Window) Contains(t time.Time) bool {
	return !t.Before(w.From) && t.Before(w.To)
}

func (w Window) valid() bool {
	return !w.From.IsZero() && w.To.After(w.From)
}

// SensorFault makes one sensor report a fault during a window. While the
// fault lasts the metric has no value and is listed in the sample's Faulted
// set: a faulty sensor is never replaced by a guessed value. A fault of the
// temperature or humidity sensor also faults the derived dew point.
type SensorFault struct {
	Metric telemetry.Metric
	Window Window
}

// CalibrationChange switches the calibration version at a given time.
type CalibrationChange struct {
	At      time.Time
	Version uint32
}

// Network describes how a station's messages travel to the backend.
type Network struct {
	// Latency is the base delay of every message.
	Latency time.Duration

	// Jitter adds a random extra delay between zero and Jitter.
	Jitter time.Duration

	// DuplicateProb is the chance that a message is delivered twice.
	DuplicateProb float64

	// DuplicateDelay bounds the extra delay of the second copy.
	DuplicateDelay time.Duration

	// ExtraDelayProb is the chance that a message is held back by
	// ExtraDelay, which makes later messages overtake it (out of order).
	ExtraDelayProb float64

	// ExtraDelay is the additional delay of a held-back message.
	ExtraDelay time.Duration

	// DrainInterval is the time between two backlog messages sent after an
	// outage. Zero selects 100 ms.
	DrainInterval time.Duration
}

// StationConfig describes one virtual tower.
type StationConfig struct {
	// Device is the hardware ID of the virtual board.
	Device devices.DeviceID

	// Env tunes the weather around the station.
	Env EnvParams

	// InitialCalibration is the calibration version at the start.
	InitialCalibration uint32

	// Calibration lists later calibration changes.
	Calibration []CalibrationChange

	// Offline lists periods without connectivity. The station keeps sampling
	// and buffers the records locally, then sends them in order when it is
	// back online. An outage that lasts past the end of the scenario leaves
	// its records undelivered.
	Offline []Window

	// Reboots lists power cycles. After a reboot the boot counter grows, the
	// sequence number starts again and the clock is not synchronised for a
	// while.
	Reboots []time.Time

	// Faults lists sensor faults.
	Faults []SensorFault

	// ClockOffset is a constant error of the device clock (a wrong clock
	// that still claims to be synchronised).
	ClockOffset time.Duration

	// ClockDriftPPM is how fast the device clock gains (positive) or loses
	// (negative) time, in parts per million, until the next synchronisation.
	ClockDriftPPM float64

	// Net describes the network path.
	Net Network
}

// GatewayConfig groups stations behind one gateway. While the gateway is
// offline all its stations are offline.
type GatewayConfig struct {
	// ID names the gateway.
	ID string

	// Offline lists periods in which the gateway is down.
	Offline []Window

	// Members are the stations behind the gateway.
	Members []devices.DeviceID
}

// Scenario is a complete, reproducible simulation.
type Scenario struct {
	// Name labels the scenario in reports.
	Name string

	// Seed makes the data reproducible.
	Seed uint64

	// Start is the first sample time.
	Start time.Time

	// Duration is how long the stations sample.
	Duration time.Duration

	// Interval is the time between samples.
	Interval time.Duration

	// Stations are the virtual towers.
	Stations []StationConfig

	// Gateways optionally group stations behind gateways.
	Gateways []GatewayConfig
}

// Validate reports whether the scenario is well formed and of a sensible
// size.
func (sc Scenario) Validate() error {
	switch {
	case strings.TrimSpace(sc.Name) == "":
		return invalid("scenario name must not be empty")
	case sc.Start.IsZero():
		return invalid("scenario start time must be set")
	case sc.Interval < time.Second:
		return invalid("sample interval must be at least 1 second")
	case sc.Duration <= 0 || sc.Duration > maxScenarioDuration:
		return invalid("scenario duration must be positive and at most 31 days")
	case len(sc.Stations) == 0 || len(sc.Stations) > maxStations:
		return invalid("scenario needs between 1 and %d stations", maxStations)
	}

	perStation := int((sc.Duration + sc.Interval - 1) / sc.Interval)
	if perStation > maxSamplesPerStation || perStation*len(sc.Stations) > maxTotalSamples {
		return invalid("scenario is too large: shorten it, use fewer stations or a longer interval")
	}

	end := sc.Start.Add(sc.Duration)
	seen := make(map[devices.DeviceID]bool, len(sc.Stations))
	for _, st := range sc.Stations {
		if err := st.validate(sc.Start, end); err != nil {
			return err
		}
		if seen[st.Device] {
			return invalid("station %s appears twice", st.Device)
		}
		seen[st.Device] = true
	}

	inGateway := make(map[devices.DeviceID]string)
	for _, gw := range sc.Gateways {
		id := strings.TrimSpace(gw.ID)
		if id == "" || len(id) > 64 {
			return invalid("gateway ID must be 1 to 64 characters")
		}
		for _, w := range gw.Offline {
			if !w.valid() {
				return invalid("gateway %s has an offline window that does not end after it starts", id)
			}
		}
		for _, member := range gw.Members {
			if !seen[member] {
				return invalid("gateway %s lists the unknown station %s", id, member)
			}
			if other, dup := inGateway[member]; dup {
				return invalid("station %s is behind both gateway %s and gateway %s", member, other, id)
			}
			inGateway[member] = id
		}
	}
	return nil
}

func (c StationConfig) validate(start, end time.Time) error {
	if err := c.Device.Validate(); err != nil {
		return err
	}
	for _, w := range c.Offline {
		if !w.valid() {
			return invalid("station %s has an offline window that does not end after it starts", c.Device)
		}
	}
	for _, r := range c.Reboots {
		if r.Before(start) || !r.Before(end) {
			return invalid("station %s has a reboot outside the scenario", c.Device)
		}
	}
	for _, f := range c.Faults {
		if !telemetry.Known(f.Metric) {
			return invalid("station %s has a fault for an unknown metric", c.Device)
		}
		if !f.Window.valid() {
			return invalid("station %s has a fault window that does not end after it starts", c.Device)
		}
	}

	n := c.Net
	if !inRange(n.DuplicateProb, 0, 1) || !inRange(n.ExtraDelayProb, 0, 1) {
		return invalid("station %s has a network probability outside 0 to 1", c.Device)
	}
	if n.Latency < 0 || n.Jitter < 0 || n.DuplicateDelay < 0 || n.ExtraDelay < 0 || n.DrainInterval < 0 {
		return invalid("station %s has a negative network delay", c.Device)
	}
	if !inRange(c.ClockDriftPPM, -maxDriftPPM, maxDriftPPM) {
		return invalid("station %s has a clock drift that is out of range", c.Device)
	}

	e := c.Env
	if !inRange(e.RainChance, 0, 1) || !inRange(e.MeanTempC, -10, 45) ||
		!inRange(e.TempSwingC, 0, 20) || !inRange(e.BatteryOffsetV, -3, 1) {
		return invalid("station %s has weather settings out of range", c.Device)
	}
	return nil
}

// inRange reports whether v is within [lo, hi]. NaN is never in range.
func inRange(v, lo, hi float64) bool {
	return v >= lo && v <= hi
}

func invalid(format string, args ...any) error {
	return apperr.New(apperr.KindInvalid, "scenario_invalid", fmt.Sprintf(format, args...))
}
