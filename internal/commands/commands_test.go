package commands

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestValidateParams(t *testing.T) {
	good := []struct {
		name string
		typ  Type
		in   map[string]any
		want map[string]any
	}{
		{"interval as a JSON number", TypeSetSamplingInterval, map[string]any{"interval_s": float64(30)}, map[string]any{"interval_s": int64(30)}},
		{"interval as an int", TypeSetSamplingInterval, map[string]any{"interval_s": 5}, map[string]any{"interval_s": int64(5)}},
		{"longest interval", TypeSetSamplingInterval, map[string]any{"interval_s": int64(3600)}, map[string]any{"interval_s": int64(3600)}},
		{"maintenance on", TypeSetMaintenance, map[string]any{"enabled": true}, map[string]any{"enabled": true}},
		{"maintenance off", TypeSetMaintenance, map[string]any{"enabled": false}, map[string]any{"enabled": false}},
		{"reboot", TypeReboot, nil, map[string]any{}},
		{"clock sync", TypeSyncClock, map[string]any{}, map[string]any{}},
	}
	for _, tt := range good {
		got, err := ValidateParams(tt.typ, tt.in)
		if err != nil || len(got) != len(tt.want) {
			t.Errorf("%s: got %v, %v; want %v", tt.name, got, err, tt.want)
			continue
		}
		for k, v := range tt.want {
			if got[k] != v {
				t.Errorf("%s: %s = %v (%T), want %v (%T)", tt.name, k, got[k], got[k], v, v)
			}
		}
	}

	bad := []struct {
		name string
		typ  Type
		in   map[string]any
		code string
	}{
		{"unknown type", "format_disk", nil, "command_type_invalid"},
		{"empty type", "", nil, "command_type_invalid"},
		{"interval missing", TypeSetSamplingInterval, map[string]any{}, "command_params_invalid"},
		{"interval too short", TypeSetSamplingInterval, map[string]any{"interval_s": 4}, "command_params_invalid"},
		{"interval too long", TypeSetSamplingInterval, map[string]any{"interval_s": 3601}, "command_params_invalid"},
		{"interval fractional", TypeSetSamplingInterval, map[string]any{"interval_s": 30.5}, "command_params_invalid"},
		{"interval a string", TypeSetSamplingInterval, map[string]any{"interval_s": "30"}, "command_params_invalid"},
		{"interval with an extra parameter", TypeSetSamplingInterval, map[string]any{"interval_s": 30, "force": true}, "command_params_invalid"},
		{"maintenance missing", TypeSetMaintenance, map[string]any{}, "command_params_invalid"},
		{"maintenance a string", TypeSetMaintenance, map[string]any{"enabled": "yes"}, "command_params_invalid"},
		{"reboot with parameters", TypeReboot, map[string]any{"delay": 1}, "command_params_invalid"},
		{"clock sync with parameters", TypeSyncClock, map[string]any{"x": 1}, "command_params_invalid"},
	}
	for _, tt := range bad {
		if _, err := ValidateParams(tt.typ, tt.in); apperr.CodeOf(err) != tt.code || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid/%s", tt.name, err, tt.code)
		}
	}
}

func TestTypeAndStatus(t *testing.T) {
	for _, typ := range []Type{TypeSetSamplingInterval, TypeReboot, TypeSyncClock, TypeSetMaintenance} {
		if !typ.Valid() {
			t.Errorf("%s must be valid", typ)
		}
	}
	if Type("").Valid() || Type("reboot ").Valid() {
		t.Error("unknown types must not be valid")
	}
	if !StatusPending.Open() || !StatusSent.Open() {
		t.Error("pending and sent are open")
	}
	for _, s := range []Status{StatusAcked, StatusRejected, StatusFailed, StatusExpired, StatusCancelled} {
		if s.Open() {
			t.Errorf("%s must not be open", s)
		}
	}
}

func TestEncode(t *testing.T) {
	issued := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	raw, err := Encode(Command{
		ID: "0b6f1c2e-9d3a-4f5b-8a7c-1d2e3f4a5b6c", Seq: 7, Type: TypeSetSamplingInterval,
		Params: map[string]any{"interval_s": int64(30)}, CreatedAt: issued, ExpiresAt: issued.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the message is not JSON: %s", raw)
	}
	params, _ := got["params"].(map[string]any)
	if got["v"] != float64(1) || got["id"] != "0b6f1c2e-9d3a-4f5b-8a7c-1d2e3f4a5b6c" || got["seq"] != float64(7) ||
		got["type"] != "set_sampling_interval" || params["interval_s"] != float64(30) ||
		got["issued_at"] != float64(issued.UnixMilli()) || got["expires_at"] != float64(issued.Add(time.Hour).UnixMilli()) {
		t.Fatalf("message = %s", raw)
	}

	raw, err = Encode(Command{ID: "x", Seq: 1, Type: TypeReboot, CreatedAt: issued, ExpiresAt: issued.Add(time.Minute)})
	if err != nil || !strings.Contains(string(raw), `"params":{}`) {
		t.Fatalf("a command without parameters must carry an empty object: %s (%v)", raw, err)
	}
}

func TestDecodeAck(t *testing.T) {
	const id = "0b6f1c2e-9d3a-4f5b-8a7c-1d2e3f4a5b6c"

	ack, err := DecodeAck([]byte(`{"v":1,"id":"` + id + `","status":"ok","detail":"done"}`))
	if err != nil || ack.ID != id || ack.Status != AckOK || ack.Detail != "done" {
		t.Fatalf("DecodeAck() = %+v, %v", ack, err)
	}
	if ack, err := DecodeAck([]byte(`{"v":1,"id":"` + strings.ToUpper(id) + `","status":"rejected"}`)); err != nil || ack.ID != id || ack.Status != AckRejected {
		t.Fatalf("an upper-case ID must be accepted in lower case: %+v, %v", ack, err)
	}
	if ack, err := DecodeAck([]byte(`{"v":1,"id":"` + id + `","status":"failed","extra":{"a":1}}`)); err != nil || ack.Status != AckFailed {
		t.Fatalf("unknown fields must be ignored: %+v, %v", ack, err)
	}
	long := strings.Repeat("é", 300)
	if ack, err := DecodeAck([]byte(`{"v":1,"id":"` + id + `","status":"ok","detail":"` + long + `"}`)); err != nil || len([]rune(ack.Detail)) != 200 {
		t.Fatalf("a long detail must be cut to 200 characters: %d (%v)", len([]rune(ack.Detail)), err)
	}

	bad := map[string]string{
		"empty":          ``,
		"not JSON":       `nope`,
		"no version":     `{"id":"` + id + `","status":"ok"}`,
		"other version":  `{"v":2,"id":"` + id + `","status":"ok"}`,
		"no ID":          `{"v":1,"status":"ok"}`,
		"bad ID":         `{"v":1,"id":"not-an-id","status":"ok"}`,
		"unknown status": `{"v":1,"id":"` + id + `","status":"done"}`,
		"no status":      `{"v":1,"id":"` + id + `"}`,
		"two values":     `{"v":1,"id":"` + id + `","status":"ok"}{"v":1}`,
		"too large":      `{"v":1,"id":"` + id + `","status":"ok","detail":"` + strings.Repeat("a", 2000) + `"}`,
		"an array":       `[1,2]`,
	}
	for name, payload := range bad {
		if _, err := DecodeAck([]byte(payload)); apperr.CodeOf(err) != "ack_invalid" {
			t.Errorf("%s: err = %v, want ack_invalid", name, err)
		}
	}
}

func TestTopics(t *testing.T) {
	if got := Topic("ESP32-S3-SIM-000001"); got != "tgs/v1/devices/ESP32-S3-SIM-000001/commands" {
		t.Errorf("Topic() = %q", got)
	}

	dev, err := ParseAckTopic("tgs/v1/devices/ESP32-S3-SIM-000001/command-acks")
	if err != nil || dev != "ESP32-S3-SIM-000001" {
		t.Fatalf("ParseAckTopic() = %q, %v", dev, err)
	}
	for _, topic := range []string{
		"", "tgs/v1/devices/ESP32-S3-SIM-000001/commands", "tgs/v1/devices/ESP32-S3-SIM-000001/telemetry",
		"tgs/v1/gateways/G/devices/ESP32-S3-SIM-000001/command-acks", "tgs/v2/devices/ESP32-S3-SIM-000001/command-acks",
		"tgs/v1/devices//command-acks", "tgs/v1/devices/bad/command-acks", "tgs/v1/devices/+/command-acks",
		"tgs/v1/devices/ESP32-S3-SIM-000001/command-acks/extra",
	} {
		if _, err := ParseAckTopic(topic); err == nil {
			t.Errorf("ParseAckTopic(%q) must fail", topic)
		}
	}
	if AckFilter != "tgs/v1/devices/+/command-acks" {
		t.Errorf("AckFilter = %q", AckFilter)
	}
}

func TestValidID(t *testing.T) {
	if !ValidID("0b6f1c2e-9d3a-4f5b-8a7c-1d2e3f4a5b6c") || ValidID("") || ValidID("0B6F1C2E-9D3A-4F5B-8A7C-1D2E3F4A5B6C") || ValidID("1") {
		t.Error("ValidID() is wrong")
	}
}
