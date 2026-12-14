// Package commands sends commands from the backend to devices and follows each
// one until the device has answered, it has expired or it was cancelled. The
// message formats are in api/mqtt/commands-v1.md.
package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
)

// Type is the kind of a command. Only the types below exist.
type Type string

// The command types.
const TypeSetSamplingInterval Type = "set_sampling_interval"

// TypeReboot restarts the device.
const TypeReboot Type = "reboot"

// TypeSyncClock makes the device synchronise its clock now.
const TypeSyncClock Type = "sync_clock"

// TypeSetMaintenance switches the maintenance mode of the device.
const TypeSetMaintenance Type = "set_maintenance"

// Limits of the sampling interval, in seconds.
const MinIntervalSeconds = 5

// MaxIntervalSeconds is the longest allowed sampling interval.
const MaxIntervalSeconds = 3600

// Valid reports whether t is a known type.
func (t Type) Valid() bool {
	switch t {
	case TypeSetSamplingInterval, TypeReboot, TypeSyncClock, TypeSetMaintenance:
		return true
	}
	return false
}

// Status is where a command stands.
type Status string

// The statuses.
const StatusPending Status = "pending"

// StatusSent means the command was published and an answer is awaited.
const StatusSent Status = "sent"

// StatusAcked means the device did it.
const StatusAcked Status = "acked"

// StatusRejected means the device refused it.
const StatusRejected Status = "rejected"

// StatusFailed means the device could not do it, or never answered.
const StatusFailed Status = "failed"

// StatusExpired means the command ran out of time before it was answered.
const StatusExpired Status = "expired"

// StatusCancelled means somebody withdrew it.
const StatusCancelled Status = "cancelled"

// Open reports whether the command can still change: it has not been answered,
// has not expired and has not been cancelled.
func (s Status) Open() bool { return s == StatusPending || s == StatusSent }

// Command is a command to a device.
type Command struct {
	RowID       int64
	ID          string
	Device      devices.DeviceID
	Station     stations.StationID
	Seq         uint64
	Type        Type
	Params      map[string]any
	Status      Status
	CreatedBy   string
	CreatedAt   time.Time
	ExpiresAt   time.Time
	SentAt      time.Time
	Attempts    int
	NextAttempt time.Time
	AckedAt     time.Time
	Detail      string
}

func invalidParams(msg string) error {
	return apperr.New(apperr.KindInvalid, "command_params_invalid", msg)
}

func toInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if n == math.Trunc(n) && math.Abs(n) < 1e15 {
			return int64(n), true
		}
	}
	return 0, false
}

// ValidateParams checks the parameters of a command and returns them in their
// normal form. Parameters that the type does not know are refused.
func ValidateParams(t Type, in map[string]any) (map[string]any, error) {
	if !t.Valid() {
		return nil, apperr.New(apperr.KindInvalid, "command_type_invalid", "the command type is not known")
	}

	switch t {
	case TypeSetSamplingInterval:
		if len(in) != 1 {
			return nil, invalidParams("give interval_s and nothing else")
		}
		n, ok := toInt(in["interval_s"])
		if !ok || n < MinIntervalSeconds || n > MaxIntervalSeconds {
			return nil, invalidParams("interval_s must be a whole number of seconds from 5 to 3600")
		}
		return map[string]any{"interval_s": n}, nil

	case TypeSetMaintenance:
		enabled, ok := in["enabled"].(bool)
		if len(in) != 1 || !ok {
			return nil, invalidParams("give enabled (true or false) and nothing else")
		}
		return map[string]any{"enabled": enabled}, nil

	default:
		if len(in) != 0 {
			return nil, invalidParams("this command takes no parameters")
		}
		return map[string]any{}, nil
	}
}

type wireCommand struct {
	V         int            `json:"v"`
	ID        string         `json:"id"`
	Seq       uint64         `json:"seq"`
	Type      Type           `json:"type"`
	Params    map[string]any `json:"params"`
	IssuedAt  int64          `json:"issued_at"`
	ExpiresAt int64          `json:"expires_at"`
}

// Encode returns the message that carries the command to the device.
func Encode(c Command) ([]byte, error) {
	params := c.Params
	if params == nil {
		params = map[string]any{}
	}
	raw, err := json.Marshal(wireCommand{
		V:         1,
		ID:        c.ID,
		Seq:       c.Seq,
		Type:      c.Type,
		Params:    params,
		IssuedAt:  c.CreatedAt.UnixMilli(),
		ExpiresAt: c.ExpiresAt.UnixMilli(),
	})
	if err != nil {
		return nil, apperr.Wrap(apperr.KindInternal, "command_encode_failed", "could not encode the command", err)
	}
	return raw, nil
}

// AckStatus is what a device says about a command.
type AckStatus string

// The acknowledgement statuses.
const AckOK AckStatus = "ok"

// AckRejected means the device refused the command.
const AckRejected AckStatus = "rejected"

// AckFailed means the device accepted the command but could not do it.
const AckFailed AckStatus = "failed"

// Ack is a device's answer to a command.
type Ack struct {
	ID     string
	Status AckStatus
	Detail string
}

const maxAckBytes = 1024

const maxDetailRunes = 200

var idPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidID reports whether s has the shape of a command ID.
func ValidID(s string) bool { return idPattern.MatchString(s) }

func invalidAck(msg string) error {
	return apperr.New(apperr.KindInvalid, "ack_invalid", msg)
}

// DecodeAck reads an acknowledgement message. Unknown fields are ignored so
// the format can grow; a detail longer than 200 characters is cut.
func DecodeAck(payload []byte) (Ack, error) {
	if len(payload) == 0 || len(payload) > maxAckBytes {
		return Ack{}, invalidAck("the acknowledgement is empty or too large")
	}

	var w struct {
		V      *int   `json:"v"`
		ID     string `json:"id"`
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&w); err != nil {
		return Ack{}, invalidAck("the acknowledgement is not valid JSON of the expected shape")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Ack{}, invalidAck("the acknowledgement must contain a single JSON value")
	}

	id := strings.ToLower(w.ID)
	switch {
	case w.V == nil || *w.V != 1:
		return Ack{}, invalidAck("the acknowledgement version is not supported")
	case !ValidID(id):
		return Ack{}, invalidAck("the command ID is not valid")
	case !utf8.ValidString(w.Detail):
		return Ack{}, invalidAck("the detail is not valid text")
	}

	status := AckStatus(w.Status)
	if status != AckOK && status != AckRejected && status != AckFailed {
		return Ack{}, invalidAck("the status must be ok, rejected or failed")
	}

	detail := w.Detail
	if utf8.RuneCountInString(detail) > maxDetailRunes {
		detail = string([]rune(detail)[:maxDetailRunes])
	}
	return Ack{ID: id, Status: status, Detail: detail}, nil
}

// AckFilter is the topic filter on which acknowledgements arrive.
const AckFilter = "tgs/v1/devices/+/command-acks"

// Topic is the topic on which a device receives its commands.
func Topic(device devices.DeviceID) string {
	return "tgs/v1/devices/" + string(device) + "/commands"
}

// ParseAckTopic returns the device an acknowledgement topic belongs to.
func ParseAckTopic(topic string) (devices.DeviceID, error) {
	parts := strings.Split(topic, "/")
	if len(parts) != 5 || parts[0] != "tgs" || parts[1] != "v1" || parts[2] != "devices" || parts[4] != "command-acks" {
		return "", apperr.New(apperr.KindInvalid, "topic_invalid", "unrecognised acknowledgement topic")
	}
	return devices.ParseDeviceID(parts[3])
}
