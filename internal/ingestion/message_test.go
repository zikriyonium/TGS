package ingestion

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/gateways"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

const testDevice devices.DeviceID = "ESP32-S3-SIM-000001"

var testNow = time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC)

func sampleFor(dev devices.DeviceID, boot uint32, seq uint64) telemetry.Sample {
	var s telemetry.Sample
	s.Key = telemetry.RecordKey{Device: dev, Boot: boot, Seq: seq}
	s.DeviceTime = testNow
	s.ClockSynced = true
	s.CalibrationVersion = 1
	s.Simulated = true
	s.Values = map[telemetry.Metric]float64{telemetry.MetricTemperatureC: 27.5}
	return s
}

func rawPayload(ts int64, values string) []byte {
	return []byte(fmt.Sprintf(`{"v":1,"boot":1,"seq":1,"ts":%d,"synced":true,"cal":1,"sim":true,"values":%s}`, ts, values))
}

func TestParseTelemetryTopic(t *testing.T) {
	direct, err := ParseTelemetryTopic("tgs/v1/devices/ESP32-S3-SIM-000001/telemetry")
	if err != nil || direct.Device != testDevice || direct.Gateway != "" {
		t.Fatalf("direct topic = %+v, %v", direct, err)
	}

	proxied, err := ParseTelemetryTopic("tgs/v1/gateways/GW-001/devices/ESP32-S3-SIM-000001/telemetry")
	if err != nil || proxied.Device != testDevice || proxied.Gateway != "GW-001" {
		t.Fatalf("gateway topic = %+v, %v", proxied, err)
	}

	invalid := []string{
		"",
		"tgs/v1/devices//telemetry",
		"tgs/v2/devices/ESP32-S3-SIM-000001/telemetry",
		"tgs/v1/devices/ESP32-S3-SIM-000001/commands",
		"tgs/v1/devices/ESP32-S3-SIM-000001/telemetry/extra",
		"tgs/v1/gateways/GW-001/telemetry",
		"tgs/v1/devices/esp32-s3-sim-000001/telemetry",
		"tgs/v1/devices/ESP32-S3-SIM-00000#/telemetry",
		"tgs/v1/devices/+/telemetry",
		"tgs/v1/gateways/gw-001/devices/ESP32-S3-SIM-000001/telemetry",
		"other/v1/devices/ESP32-S3-SIM-000001/telemetry",
	}
	for _, topic := range invalid {
		if _, err := ParseTelemetryTopic(topic); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("ParseTelemetryTopic(%q) error = %v, want invalid", topic, err)
		}
	}
}

func TestTopicBuildersRoundTrip(t *testing.T) {
	info, err := ParseTelemetryTopic(TelemetryTopic(testDevice))
	if err != nil || info.Device != testDevice || info.Gateway != "" {
		t.Fatalf("TelemetryTopic round trip = %+v, %v", info, err)
	}

	gw := gateways.GatewayID("GW-007")
	info, err = ParseTelemetryTopic(GatewayTelemetryTopic(gw, testDevice))
	if err != nil || info.Device != testDevice || info.Gateway != gw {
		t.Fatalf("GatewayTelemetryTopic round trip = %+v, %v", info, err)
	}
}

func TestPayloadRoundTrip(t *testing.T) {
	received := testNow.Add(time.Second)

	healthy := sampleFor(testDevice, 3, 42)
	healthy.CalibrationVersion = 7
	healthy.Values[telemetry.MetricHumidityPct] = 68

	withFault := sampleFor(testDevice, 1, 2)
	withFault.Faulted = map[telemetry.Metric]bool{telemetry.MetricSoilMoisturePct: true}

	unsynced := sampleFor(testDevice, 2, 1)
	unsynced.ClockSynced = false
	unsynced.DeviceTime = time.UnixMilli(20000).UTC()

	for name, in := range map[string]telemetry.Sample{"healthy": healthy, "with fault": withFault, "unsynced": unsynced} {
		payload, err := EncodeTelemetry(in)
		if err != nil {
			t.Fatalf("%s: EncodeTelemetry() error = %v", name, err)
		}
		out, err := DecodeTelemetry(testDevice, payload, received)
		if err != nil {
			t.Fatalf("%s: DecodeTelemetry(%s) error = %v", name, payload, err)
		}

		if out.Key != in.Key || !out.DeviceTime.Equal(in.DeviceTime) || out.ClockSynced != in.ClockSynced ||
			out.CalibrationVersion != in.CalibrationVersion || out.Simulated != in.Simulated ||
			!out.ReceivedAt.Equal(received) {
			t.Errorf("%s: metadata differs: %+v vs %+v", name, out, in)
		}
		if !reflect.DeepEqual(out.Values, in.Values) {
			t.Errorf("%s: values differ: %v vs %v", name, out.Values, in.Values)
		}
		if len(out.Faulted) != len(in.Faulted) {
			t.Errorf("%s: faults differ: %v vs %v", name, out.Faulted, in.Faulted)
		}
		for m := range in.Faulted {
			if !out.Faulted[m] {
				t.Errorf("%s: fault %s was lost", name, m)
			}
		}
	}
}

func TestDecodeRejectsBadPayloads(t *testing.T) {
	received := testNow.Add(time.Minute)
	ms := testNow.UnixMilli()

	tests := []struct {
		name    string
		payload []byte
		code    string
	}{
		{"empty", nil, "payload_size_invalid"},
		{"too large", []byte(strings.Repeat("x", 5000)), "payload_size_invalid"},
		{"not JSON", []byte("{"), "payload_invalid"},
		{"trailing data", []byte(`{"v":1} extra`), "payload_invalid"},
		{"wrong type", []byte(`{"v":"one"}`), "payload_invalid"},
		{"negative sequence", []byte(`{"v":1,"boot":1,"seq":-1,"ts":1,"synced":true,"cal":1,"values":{"temperature_c":1}}`), "payload_invalid"},
		{"unsupported version", []byte(fmt.Sprintf(`{"v":2,"boot":1,"seq":1,"ts":%d,"synced":true,"cal":1,"values":{"temperature_c":1}}`, ms)), "payload_version_unsupported"},
		{"missing boot", []byte(fmt.Sprintf(`{"v":1,"seq":1,"ts":%d,"synced":true,"cal":1,"values":{"temperature_c":1}}`, ms)), "payload_field_missing"},
		{"missing sequence", []byte(fmt.Sprintf(`{"v":1,"boot":1,"ts":%d,"synced":true,"cal":1,"values":{"temperature_c":1}}`, ms)), "payload_field_missing"},
		{"missing timestamp", []byte(`{"v":1,"boot":1,"seq":1,"synced":true,"cal":1,"values":{"temperature_c":1}}`), "payload_field_missing"},
		{"missing synced", []byte(fmt.Sprintf(`{"v":1,"boot":1,"seq":1,"ts":%d,"cal":1,"values":{"temperature_c":1}}`, ms)), "payload_field_missing"},
		{"missing calibration", []byte(fmt.Sprintf(`{"v":1,"boot":1,"seq":1,"ts":%d,"synced":true,"values":{"temperature_c":1}}`, ms)), "payload_field_missing"},
		{"negative timestamp", rawPayload(-1, `{"temperature_c":1}`), "payload_timestamp_invalid"},
		{"timestamp beyond year 9999", rawPayload(maxTimestampMS+1, `{"temperature_c":1}`), "payload_timestamp_invalid"},
		{"null value", rawPayload(ms, `{"temperature_c":null}`), "payload_value_invalid"},
		{"unknown metric", rawPayload(ms, `{"wind_kmh":5}`), "metric_unknown"},
		{"value out of range", rawPayload(ms, `{"temperature_c":500}`), "metric_out_of_range"},
		{"neither values nor faults", rawPayload(ms, `{}`), "sample_empty"},
		{"clock far in the future", rawPayload(ms+30*60*1000, `{"temperature_c":1}`), "sample_time_in_future"},
		{"value and fault together", []byte(fmt.Sprintf(`{"v":1,"boot":1,"seq":1,"ts":%d,"synced":true,"cal":1,"values":{"temperature_c":1},"faulted":["temperature_c"]}`, ms)), "sample_fault_conflict"},
	}
	for _, tt := range tests {
		_, err := DecodeTelemetry(testDevice, tt.payload, received)
		if apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: DecodeTelemetry() = %v (code %q), want invalid/%s", tt.name, err, apperr.CodeOf(err), tt.code)
		}
	}
}

func TestDecodeIgnoresUnknownTopLevelFields(t *testing.T) {
	payload := []byte(fmt.Sprintf(`{"v":1,"boot":1,"seq":1,"ts":%d,"synced":true,"cal":1,"values":{"temperature_c":20},"extra":{"a":1}}`, testNow.UnixMilli()))
	if _, err := DecodeTelemetry(testDevice, payload, testNow.Add(time.Second)); err != nil {
		t.Fatalf("an unknown top-level field must be ignored, got %v", err)
	}
}

func TestDecodeSimulatedFlagDefaultsToFalse(t *testing.T) {
	payload := []byte(fmt.Sprintf(`{"v":1,"boot":1,"seq":1,"ts":%d,"synced":true,"cal":1,"values":{"temperature_c":20}}`, testNow.UnixMilli()))
	s, err := DecodeTelemetry(testDevice, payload, testNow.Add(time.Second))
	if err != nil || s.Simulated {
		t.Fatalf("a payload without sim must not be simulated: %+v, %v", s, err)
	}
}
