package simulation

import (
	"math"
	"time"

	"github.com/zikriyonium/TGS/internal/telemetry"
)

// istOffset is India Standard Time (UTC+05:30), the time zone the daily
// weather pattern follows.
const istOffset = 5*time.Hour + 30*time.Minute

// EnvParams tunes the simulated weather around one station.
type EnvParams struct {
	// MeanTempC is the average temperature in degrees Celsius.
	MeanTempC float64

	// TempSwingC is the daily temperature amplitude. The warmest time of the
	// day is 14:00 IST.
	TempSwingC float64

	// RainChance is the probability that a given IST hour is rainy (0 to 1).
	RainChance float64

	// BatteryOffsetV is added to the battery voltage. A negative value
	// simulates a weak battery.
	BatteryOffsetV float64
}

// DefaultEnv returns mild weather with occasional rain.
func DefaultEnv() EnvParams {
	return EnvParams{MeanTempC: 26, TempSwingC: 6, RainChance: 0.04}
}

const (
	chTemp uint64 = iota + 1
	chHumidity
	chPressure
	chSoil
	chBattery
	chRain
	chRainAmount
)

// Environment produces the values a station's sensors would measure. It is a
// pure function of time: asking for the same instant always gives the same
// answer, whatever was asked before.
type Environment struct {
	seed uint64
	p    EnvParams
}

// NewEnvironment creates an Environment.
func NewEnvironment(seed uint64, p EnvParams) *Environment {
	return &Environment{seed: seed, p: p}
}

// At returns one value per metric at time t. interval is the time between
// samples; rain is the amount that fell during one interval.
func (e *Environment) At(t time.Time, interval time.Duration) map[telemetry.Metric]float64 {
	hour := hourOfDayIST(t)
	unix := float64(t.Unix())

	temp := e.p.MeanTempC + e.p.TempSwingC*math.Sin(2*math.Pi*(hour-8)/24) + e.noise(chTemp, t, 0.4)
	humidity := clamp(90-2.2*(temp-18)+e.noise(chHumidity, t, 1.5), 20, 99)
	pressure := 1008 + 3*math.Sin(2*math.Pi*unix/(36*3600)) + math.Sin(2*math.Pi*(hour-4)/12) + e.noise(chPressure, t, 0.1)

	hourIdx := istHourIndex(t)
	recentRain := 0.0
	for k := int64(0); k < 6; k++ {
		recentRain += e.rainRate(hourIdx - k)
	}
	soil := clamp(38+6*math.Sin(2*math.Pi*unix/(72*3600))+3*recentRain+e.noise(chSoil, t, 0.3), 5, 95)
	rain := e.rainRate(hourIdx) * interval.Hours()
	battery := 3.75 + 0.2*math.Sin(2*math.Pi*(hour-8)/24) + e.p.BatteryOffsetV + e.noise(chBattery, t, 0.01)

	out := make(map[telemetry.Metric]float64, 7)
	out[telemetry.MetricTemperatureC] = round2(temp)
	out[telemetry.MetricHumidityPct] = round2(humidity)
	out[telemetry.MetricPressureHPa] = round2(pressure)
	out[telemetry.MetricDewPointC] = round2(dewPointC(temp, humidity))
	out[telemetry.MetricSoilMoisturePct] = round2(soil)
	out[telemetry.MetricRainMM] = round2(rain)
	out[telemetry.MetricBatteryV] = round2(battery)
	return out
}

func (e *Environment) noise(ch uint64, t time.Time, amp float64) float64 {
	u := hashUnit(e.seed^mix(ch), uint64(t.Unix()))
	return (u - 0.5) * 2 * amp
}

// rainRate returns the rain intensity in mm per hour of one IST hour.
func (e *Environment) rainRate(hour int64) float64 {
	if e.p.RainChance <= 0 {
		return 0
	}
	h := uint64(hour)
	if hashUnit(e.seed^mix(chRain), h) >= e.p.RainChance {
		return 0
	}
	return 1 + 9*hashUnit(e.seed^mix(chRainAmount), h)
}

// dewPointC computes the dew point with the Magnus formula. The constants are
// a common choice (Sonntag 1990) used only by the simulator: the backend never
// computes dew points, it stores what the station reports.
func dewPointC(tempC, humidityPct float64) float64 {
	const a, b = 17.62, 243.12
	gamma := math.Log(humidityPct/100) + a*tempC/(b+tempC)
	return b * gamma / (a - gamma)
}

func hourOfDayIST(t time.Time) float64 {
	l := t.UTC().Add(istOffset)
	return float64(l.Hour()) + float64(l.Minute())/60 + float64(l.Second())/3600
}

func istHourIndex(t time.Time) int64 {
	return (t.Unix() + int64(istOffset/time.Second)) / 3600
}

func clamp(v, lo, hi float64) float64 {
	return math.Max(lo, math.Min(hi, v))
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}
