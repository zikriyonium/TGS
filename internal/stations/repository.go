package stations

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
)

// Repository stores stations and their device bindings.
//
// Error contract (apperr kinds): KindNotFound when a station or binding does
// not exist, KindConflict for duplicates, overlapping bindings and closed
// stations, KindInvalid for malformed input. Implementations must be safe for
// concurrent use and must honour context cancellation.
type Repository interface {
	// Create stores a new station. The ID, the code and (among open stations)
	// the name within a district must be unique.
	Create(ctx context.Context, s Station) error

	GetByID(ctx context.Context, id StationID) (Station, error)

	GetByCode(ctx context.Context, code StationCode) (Station, error)

	// Close closes a station at time at and closes its open binding.
	Close(ctx context.Context, id StationID, at time.Time) error

	// BindDevice adds a binding. It must not overlap another binding of the
	// same station or of the same device.
	BindDevice(ctx context.Context, b Binding) error

	// ReplaceDevice closes the station's open binding at time at and opens a
	// binding for device from the same instant.
	ReplaceDevice(ctx context.Context, id StationID, device devices.DeviceID, at time.Time) error

	// Bindings returns the station's bindings ordered by start time.
	Bindings(ctx context.Context, id StationID) ([]Binding, error)

	// StationForDevice returns the station the device served at time when.
	StationForDevice(ctx context.Context, device devices.DeviceID, when time.Time) (StationID, error)
}

// ActiveDevice returns the device that was bound at instant when, if any.
func ActiveDevice(bindings []Binding, when time.Time) (devices.DeviceID, bool) {
	for _, b := range bindings {
		if b.ActiveAt(when) {
			return b.DeviceID, true
		}
	}
	return "", false
}
