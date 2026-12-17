// Package audit records who did what.
//
// Services already write an "audit" log message for every change (see the
// calls of Logger.InfoContext(ctx, "audit", ...)). Handler picks those
// messages out of the log and hands them to a Writer, which stores them in the
// database in batches. Only a fixed list of attributes is kept, so something
// private that ends up in a log message by mistake (an e-mail address, a
// token) never reaches the table.
//
// This is a best-effort record: if the queue is full or the process stops
// before the database could be reached, events are lost from the table. They
// are still in the log.
package audit

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// MaxDetails is the largest number of details of one event, and MaxValue the
// longest value of a detail, in bytes.
const MaxDetails = 20

// MaxValue is the longest value of a detail.
const MaxValue = 200

var actionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

var keyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

var sourcePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var devicePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{6,62}[A-Z0-9]$`)

// Event is one thing somebody did.
type Event struct {
	// At is when it happened.
	At time.Time

	// Source is the process that recorded it: api or worker.
	Source string

	// Action is what was done, in snake case, for example station_created.
	Action string

	// Actor is the account ID (the identity provider's subject) of whoever did
	// it. Empty for what the system did on its own.
	Actor string

	// Station is the UUID of the station it concerns, if any.
	Station string

	// Subject is the account the action affected, if any.
	Subject string

	// Device is the device it concerns, if any.
	Device string

	// Target is the ID of the object it concerns (a command, an invite, ...).
	Target string

	// Details are a few more facts, from the fixed list of keys.
	Details map[string]string
}

func invalid(msg string) error {
	return apperr.New(apperr.KindInvalid, "audit_event_invalid", msg)
}

func badText(s string, limit int) bool {
	return len(s) > limit || !utf8.ValidString(s) || strings.ContainsRune(s, 0)
}

// Validate reports whether the event can be stored.
func (e Event) Validate() error {
	switch {
	case e.At.IsZero():
		return invalid("an audit event needs a time")
	case !sourcePattern.MatchString(e.Source):
		return invalid("the source is not valid")
	case !actionPattern.MatchString(e.Action):
		return invalid("the action must be in snake case")
	case badText(e.Actor, 255) || badText(e.Subject, 255) || badText(e.Target, 200):
		return invalid("the actor, subject or target is not valid text of a reasonable size")
	case e.Station != "" && !uuidPattern.MatchString(e.Station):
		return invalid("the station must be a UUID")
	case e.Device != "" && !devicePattern.MatchString(e.Device):
		return invalid("the device is not a valid device ID")
	case len(e.Details) > MaxDetails:
		return invalid("an event may have at most 20 details")
	}
	for k, v := range e.Details {
		if !keyPattern.MatchString(k) || badText(v, MaxValue) {
			return invalid("a detail has an invalid key or value")
		}
	}
	return nil
}

// Record is a stored event.
type Record struct {
	Event
	ID int64
}

// Filter selects the events to list. An empty field does not filter.
type Filter struct {
	Station string
	Actor   string
	Action  string
	Subject string
	From    time.Time
	To      time.Time
}

// Store writes events.
type Store interface {
	// Insert stores the events in one go. A malformed event is refused with
	// KindInvalid and nothing is stored.
	Insert(ctx context.Context, events []Event) error
}

// Reader lists events.
type Reader interface {
	// List returns the events that match the filter, newest first, at most
	// limit of them (1 to 500). A beforeID above zero keeps only older events.
	List(ctx context.Context, f Filter, beforeID int64, limit int) ([]Record, error)
}

// Purger deletes old events.
type Purger interface {
	// PurgeBefore deletes the events that happened before the given time and
	// returns how many there were.
	PurgeBefore(ctx context.Context, before time.Time) (int, error)
}

// Sink receives events. Emit must not block.
type Sink interface {
	Emit(e Event)
}
