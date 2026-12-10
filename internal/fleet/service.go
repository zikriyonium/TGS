// Package fleet implements the administration of the fleet: creating and
// closing stations, registering and revoking devices, and binding devices to
// stations. It adds the business rules on top of the stations repository and
// the device registry; permissions are checked by the caller (the API layer).
package fleet

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

const codePrefix = "TANZIL"

// maxFutureSkew is how far in the future a binding may start. It tolerates a
// small difference between the clock of the caller and the clock of the
// server.
const maxFutureSkew = 5 * time.Minute

// Deps are the collaborators of a Service.
type Deps struct {
	// Stations stores stations and their bindings. Required.
	Stations stations.Repository

	// Devices is the registry of devices. Required.
	Devices devices.Registry

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// Entropy is the source of randomness for station IDs. Nil uses
	// crypto/rand.
	Entropy io.Reader

	// Logger receives audit messages. Nil uses slog.Default().
	Logger *slog.Logger
}

// Service runs the fleet administration.
type Service struct {
	d Deps
}

// NewService creates a Service.
func NewService(d Deps) (*Service, error) {
	if d.Stations == nil || d.Devices == nil {
		return nil, apperr.New(apperr.KindInvalid, "fleet_config_invalid", "a station repository and a device registry are required")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{d: d}, nil
}

func (s *Service) now() time.Time { return s.d.Clock.Now().UTC() }

func (s *Service) audit(ctx context.Context, action, actor string, args ...any) {
	all := append([]any{"action", action, "actor", actor}, args...)
	s.d.Logger.InfoContext(ctx, "audit", all...)
}

func checkActor(actor string) error {
	if actor == "" || len(actor) > 255 {
		return apperr.New(apperr.KindInvalid, "actor_invalid", "the person making the change must be identified")
	}
	return nil
}

// StationInput describes a station to create.
type StationInput struct {
	Name     string
	Village  string
	District string
	State    string

	// Code is optional. Without it the code is derived from the name
	// (TANZIL plus the name in capitals without spaces), which needs an ASCII
	// name. With it the code must start with TANZIL; use this for names in
	// other scripts.
	Code string
}

// CreateStation creates a station.
func (s *Service) CreateStation(ctx context.Context, actor string, in StationInput) (stations.Station, error) {
	if err := checkActor(actor); err != nil {
		return stations.Station{}, err
	}

	var code stations.StationCode
	if in.Code != "" {
		c, err := stations.ParseStationCode(in.Code)
		if err != nil {
			return stations.Station{}, err
		}
		if !strings.HasPrefix(string(c), codePrefix) {
			return stations.Station{}, apperr.New(apperr.KindInvalid, "station_code_invalid", "station code must start with "+codePrefix)
		}
		code = c
	} else {
		c, err := stations.DeriveStationCode(in.Name)
		if err != nil {
			return stations.Station{}, err
		}
		code = c
	}

	id, err := stations.NewStationID(s.d.Clock, s.d.Entropy)
	if err != nil {
		return stations.Station{}, err
	}
	st := stations.Station{
		ID:        id,
		Code:      code,
		Name:      in.Name,
		Village:   in.Village,
		District:  in.District,
		State:     in.State,
		CreatedAt: s.now(),
	}
	if err := st.Validate(); err != nil {
		return stations.Station{}, err
	}
	if err := s.d.Stations.Create(ctx, st); err != nil {
		return stations.Station{}, err
	}

	s.audit(ctx, "station_created", actor, "station", st.ID.String(), "code", string(st.Code))
	return st, nil
}

// CloseStation closes a station now and ends its open device binding.
func (s *Service) CloseStation(ctx context.Context, actor string, id stations.StationID) (stations.Station, error) {
	if err := checkActor(actor); err != nil {
		return stations.Station{}, err
	}
	if err := s.d.Stations.Close(ctx, id, s.now()); err != nil {
		return stations.Station{}, err
	}
	st, err := s.d.Stations.GetByID(ctx, id)
	if err != nil {
		return stations.Station{}, err
	}
	s.audit(ctx, "station_closed", actor, "station", id.String())
	return st, nil
}

// RegisterDevice adds a device to the registry. Whether it is simulated is
// fixed from now on.
func (s *Service) RegisterDevice(ctx context.Context, actor string, id devices.DeviceID, simulated bool) (devices.Device, error) {
	if err := checkActor(actor); err != nil {
		return devices.Device{}, err
	}
	d, err := s.d.Devices.Register(ctx, id, simulated, s.now())
	if err != nil {
		return devices.Device{}, err
	}
	s.audit(ctx, "device_registered", actor, "device", string(id), "simulated", simulated)
	return d, nil
}

// RevokeDevice revokes a device. It stops being accepted by ingestion, once
// the workers' device cache has expired. Its station bindings stay as history.
func (s *Service) RevokeDevice(ctx context.Context, actor string, id devices.DeviceID) (devices.Device, error) {
	if err := checkActor(actor); err != nil {
		return devices.Device{}, err
	}
	if err := id.Validate(); err != nil {
		return devices.Device{}, err
	}
	d, err := s.d.Devices.Revoke(ctx, id, s.now())
	if err != nil {
		return devices.Device{}, err
	}
	s.audit(ctx, "device_revoked", actor, "device", string(id))
	return d, nil
}

// GetDevice returns a registered device.
func (s *Service) GetDevice(ctx context.Context, id devices.DeviceID) (devices.Device, error) {
	if err := id.Validate(); err != nil {
		return devices.Device{}, err
	}
	return s.d.Devices.Get(ctx, id)
}

// ListDevices returns up to limit devices with an ID above afterID.
func (s *Service) ListDevices(ctx context.Context, afterID devices.DeviceID, limit int) ([]devices.Device, error) {
	return s.d.Devices.List(ctx, afterID, limit)
}

// usable checks that a device is registered and not revoked.
func (s *Service) usable(ctx context.Context, id devices.DeviceID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	d, err := s.d.Devices.Get(ctx, id)
	if err != nil {
		if apperr.CodeOf(err) == "device_not_found" {
			return apperr.New(apperr.KindNotFound, "device_not_registered", "the device is not registered; register it first")
		}
		return err
	}
	if d.Revoked() {
		return apperr.New(apperr.KindConflict, "device_revoked", "the device has been revoked")
	}
	return nil
}

// BindDevice installs a device at a station from time from (now when zero).
func (s *Service) BindDevice(ctx context.Context, actor string, station stations.StationID, device devices.DeviceID, from time.Time) (stations.Binding, error) {
	if err := checkActor(actor); err != nil {
		return stations.Binding{}, err
	}
	now := s.now()
	if from.IsZero() {
		from = now
	}
	from = from.UTC()
	if from.After(now.Add(maxFutureSkew)) {
		return stations.Binding{}, apperr.New(apperr.KindInvalid, "binding_in_future", "a binding cannot start in the future")
	}
	if err := s.usable(ctx, device); err != nil {
		return stations.Binding{}, err
	}

	b := stations.Binding{StationID: station, DeviceID: device, From: from}
	if err := s.d.Stations.BindDevice(ctx, b); err != nil {
		return stations.Binding{}, err
	}
	s.audit(ctx, "device_bound", actor, "station", station.String(), "device", string(device))
	return b, nil
}

// ReplaceDevice ends the station's current binding at time at (now when zero)
// and binds a new device from the same instant.
func (s *Service) ReplaceDevice(ctx context.Context, actor string, station stations.StationID, device devices.DeviceID, at time.Time) (stations.Binding, error) {
	if err := checkActor(actor); err != nil {
		return stations.Binding{}, err
	}
	now := s.now()
	if at.IsZero() {
		at = now
	}
	at = at.UTC()
	if at.After(now.Add(maxFutureSkew)) {
		return stations.Binding{}, apperr.New(apperr.KindInvalid, "binding_in_future", "a binding cannot start in the future")
	}
	if err := s.usable(ctx, device); err != nil {
		return stations.Binding{}, err
	}

	if err := s.d.Stations.ReplaceDevice(ctx, station, device, at); err != nil {
		return stations.Binding{}, err
	}
	s.audit(ctx, "device_replaced", actor, "station", station.String(), "device", string(device))
	return stations.Binding{StationID: station, DeviceID: device, From: at}, nil
}

// Bindings returns the device history of a station, oldest first.
func (s *Service) Bindings(ctx context.Context, station stations.StationID) ([]stations.Binding, error) {
	return s.d.Stations.Bindings(ctx, station)
}
