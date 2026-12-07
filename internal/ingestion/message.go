// Package ingestion turns MQTT messages into stored telemetry.
//
// A message is accepted only if its topic names a registered device, its
// payload is valid version-1 telemetry and the simulated flag of the payload
// matches the device registration. Messages that cannot be accepted are kept
// in a dead-letter store; messages that cannot be stored because a dependency
// is down are retried and not acknowledged.
package ingestion

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/gateways"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// DeviceTelemetryFilter matches the telemetry topics of devices that publish
// directly.
const DeviceTelemetryFilter = "tgs/v1/devices/+/telemetry"

// GatewayTelemetryFilter matches the telemetry topics of gateways publishing
// on behalf of devices.
const GatewayTelemetryFilter = "tgs/v1/gateways/+/devices/+/telemetry"

// PayloadVersion is the only payload version this package understands.
const PayloadVersion = 1

const maxPayloadBytes = 4096

// maxTimestampMS is 9999-12-31T23:59:59.999Z in Unix milliseconds.
const maxTimestampMS = 253402300799999

// TelemetryTopic returns the topic a device publishes its telemetry to.
func TelemetryTopic(device devices.DeviceID) string {
	return "tgs/v1/devices/" + string(device) + "/telemetry"
}

// GatewayTelemetryTopic returns the topic a gateway publishes telemetry of
// one of its devices to.
func GatewayTelemetryTopic(gateway gateways.GatewayID, device devices.DeviceID) string {
	return "tgs/v1/gateways/" + string(gateway) + "/devices/" + string(device) + "/telemetry"
}

// TopicInfo is what a telemetry topic says about the sender.
type TopicInfo struct {
	Device  devices.DeviceID
	Gateway gateways.GatewayID
}

// ParseTelemetryTopic extracts the device (and gateway, if any) from a
// telemetry topic. Gateway is empty for devices that publish directly.
func ParseTelemetryTopic(topic string) (TopicInfo, error) {
	parts := strings.Split(topic, "/")

	var deviceText, gatewayText string
	switch {
	case len(parts) == 5 && parts[0] == "tgs" && parts[1] == "v1" && parts[2] == "devices" && parts[4] == "telemetry":
		deviceText = parts[3]
	case len(parts) == 7 && parts[0] == "tgs" && parts[1] == "v1" && parts[2] == "gateways" &&
		parts[4] == "devices" && parts[6] == "telemetry":
		gatewayText, deviceText = parts[3], parts[5]
	default:
		return TopicInfo{}, apperr.New(apperr.KindInvalid, "topic_invalid", "unrecognised telemetry topic")
	}

	device, err := devices.ParseDeviceID(deviceText)
	if err != nil {
		return TopicInfo{}, err
	}
	info := TopicInfo{Device: device}
	if gatewayText != "" {
		gateway, err := gateways.ParseGatewayID(gatewayText)
		if err != nil {
			return TopicInfo{}, err
		}
		info.Gateway = gateway
	}
	return info, nil
}

// wirePayload is the JSON form of a telemetry message. Pointers mark fields
// that must be present.
type wirePayload struct {
	V int `json:"v"`

	Boot *uint32 `json:"boot"`

	Seq *uint64 `json:"seq"`

	TS *int64 `json:"ts"`

	Synced *bool `json:"synced"`

	Cal *uint32 `json:"cal"`

	Sim bool `json:"sim"`

	Values map[string]*float64 `json:"values"`

	Faulted []string `json:"faulted,omitempty"`
}

// DecodeTelemetry turns a payload into a validated sample. The device comes
// from the topic. receivedAt is the time the backend received the message.
// Every failure is an apperr.KindInvalid error.
func DecodeTelemetry(device devices.DeviceID, payload []byte, receivedAt time.Time) (telemetry.Sample, error) {
	if len(payload) == 0 || len(payload) > maxPayloadBytes {
		return telemetry.Sample{}, apperr.New(apperr.KindInvalid, "payload_size_invalid", "payload size is out of range")
	}

	var w wirePayload
	if err := json.Unmarshal(payload, &w); err != nil {
		return telemetry.Sample{}, apperr.Wrap(apperr.KindInvalid, "payload_invalid", "payload is not valid telemetry JSON", err)
	}
	if w.V != PayloadVersion {
		return telemetry.Sample{}, apperr.New(apperr.KindInvalid, "payload_version_unsupported", "payload version is not supported")
	}
	if w.Boot == nil || w.Seq == nil || w.TS == nil || w.Synced == nil || w.Cal == nil {
		return telemetry.Sample{}, apperr.New(apperr.KindInvalid, "payload_field_missing", "payload lacks a required field")
	}
	if *w.TS < 0 || *w.TS > maxTimestampMS {
		return telemetry.Sample{}, apperr.New(apperr.KindInvalid, "payload_timestamp_invalid", "payload timestamp is out of range")
	}

	var s telemetry.Sample
	s.Key = telemetry.RecordKey{Device: device, Boot: *w.Boot, Seq: *w.Seq}
	s.DeviceTime = time.UnixMilli(*w.TS).UTC()
	s.ReceivedAt = receivedAt.UTC()
	s.ClockSynced = *w.Synced
	s.CalibrationVersion = *w.Cal
	s.Simulated = w.Sim

	s.Values = make(map[telemetry.Metric]float64, len(w.Values))
	for name, v := range w.Values {
		if v == nil {
			return telemetry.Sample{}, apperr.New(apperr.KindInvalid, "payload_value_invalid", "a metric value is null")
		}
		s.Values[telemetry.Metric(name)] = *v
	}
	if len(w.Faulted) > 0 {
		s.Faulted = make(map[telemetry.Metric]bool, len(w.Faulted))
		for _, name := range w.Faulted {
			s.Faulted[telemetry.Metric(name)] = true
		}
	}

	if err := s.Validate(); err != nil {
		return telemetry.Sample{}, err
	}
	return s, nil
}

// EncodeTelemetry builds the payload of a sample. It does not validate: the
// simulator uses it to send deliberately broken samples too.
func EncodeTelemetry(s telemetry.Sample) ([]byte, error) {
	boot, seq, ts, synced, cal := s.Key.Boot, s.Key.Seq, s.DeviceTime.UnixMilli(), s.ClockSynced, s.CalibrationVersion

	w := wirePayload{V: PayloadVersion, Boot: &boot, Seq: &seq, TS: &ts, Synced: &synced, Cal: &cal, Sim: s.Simulated}
	w.Values = make(map[string]*float64, len(s.Values))
	for m, v := range s.Values {
		value := v
		w.Values[string(m)] = &value
	}
	for m, isFaulted := range s.Faulted {
		if isFaulted {
			w.Faulted = append(w.Faulted, string(m))
		}
	}
	slices.Sort(w.Faulted)

	return json.Marshal(w)
}
