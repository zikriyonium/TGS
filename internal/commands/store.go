package commands

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
)

// NewCommand is what a Store needs to create a command.
type NewCommand struct {
	Device  devices.DeviceID
	Station stations.StationID
	Type    Type
	Params  map[string]any
	By      string
	At      time.Time
	Expires time.Time

	// MaxOpen is how many open commands one device may have.
	MaxOpen int
}

// NotFound is the error for a command that does not exist, or that belongs to
// another station or device than the one asked about.
func NotFound() error {
	return apperr.New(apperr.KindNotFound, "command_not_found", "command not found")
}

// QueueFull is the error when a device already has too many open commands.
func QueueFull() error {
	return apperr.New(apperr.KindConflict, "command_queue_full", "this device already has too many commands waiting")
}

// NotCancellable is the error for cancelling a command that is already over.
func NotCancellable() error {
	return apperr.New(apperr.KindConflict, "command_not_cancellable", "the command is already finished")
}

// Store keeps commands.
//
// Create numbers the command with the next sequence number of its device and
// sets it pending and due at At. Errors are apperr errors: QueueFull,
// NotFound, NotCancellable and KindInvalid for malformed input.
type Store interface {
	Create(ctx context.Context, n NewCommand) (Command, error)

	// Get returns a command of the station.
	Get(ctx context.Context, station stations.StationID, id string) (Command, error)

	// List returns the commands of a station, newest first, at most limit
	// (1 to 500). A beforeRowID above zero keeps only older commands.
	List(ctx context.Context, station stations.StationID, beforeRowID int64, limit int) ([]Command, error)

	// Cancel withdraws an open command. Cancelling a cancelled command
	// returns it as it is.
	Cancel(ctx context.Context, station stations.StationID, id, by string, at time.Time) (Command, error)

	// Due returns up to limit open commands whose next attempt is due at now
	// and that have not expired, oldest first.
	Due(ctx context.Context, now time.Time, limit int) ([]Command, error)

	// MarkSent records a publish: the command is sent, its attempts grow by
	// one and the next attempt is due at nextAttempt.
	MarkSent(ctx context.Context, id string, at, nextAttempt time.Time) error

	// MarkFailed gives up on an open command.
	MarkFailed(ctx context.Context, id string, at time.Time, detail string) error

	// ExpireDue marks the open commands that have expired and returns how
	// many there were.
	ExpireDue(ctx context.Context, now time.Time) (int, error)

	// Ack applies a device's answer. The command must belong to the device;
	// otherwise it is NotFound. An answer to a command that is no longer open
	// changes nothing and applied is false.
	Ack(ctx context.Context, device devices.DeviceID, ack Ack, at time.Time) (c Command, applied bool, err error)

	// PurgeFinishedBefore deletes commands that are not open and were created
	// before the given time.
	PurgeFinishedBefore(ctx context.Context, before time.Time) (int, error)
}
