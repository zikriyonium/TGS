package devices

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Device is a registered physical board.
type Device struct {
	ID        DeviceID
	Simulated bool
	CreatedAt time.Time
	RevokedAt time.Time
}

// Revoked reports whether the device has been revoked.
func (d Device) Revoked() bool { return !d.RevokedAt.IsZero() }

// Registry stores the registered devices.
//
// Errors are apperr errors: KindConflict with code device_exists when a
// device is registered twice, KindNotFound with code device_not_found, and
// KindInvalid for malformed input. A device's simulated flag never changes.
type Registry interface {
	// Register adds a device. at is the registration time.
	Register(ctx context.Context, id DeviceID, simulated bool, at time.Time) (Device, error)

	Get(ctx context.Context, id DeviceID) (Device, error)

	// Revoke marks the device revoked at time at (never before it was
	// registered). Revoking an already revoked device changes nothing and
	// returns it as it is.
	Revoke(ctx context.Context, id DeviceID, at time.Time) (Device, error)

	// List returns the devices whose ID is greater than afterID (revoked ones
	// included), ordered by ID, at most limit of them (1 to 1000).
	List(ctx context.Context, afterID DeviceID, limit int) ([]Device, error)
}

// DeviceNotFound is the error for a device that is not registered.
func DeviceNotFound() error {
	return apperr.New(apperr.KindNotFound, "device_not_found", "device not found")
}
