// Package eventbus defines the publish/subscribe contract used between
// domain modules, and ships an in-memory implementation (see Memory).
//
// Domain code depends only on the interfaces in this file. A different
// transport (for example Kafka or Redpanda) can be introduced later by
// providing another implementation, without changing the domains.
package eventbus

import (
	"context"
	"time"
)

// Event is the envelope carried by the bus. Payload encoding is owned by the
// publishing domain and described by its event schema (see api/events).
type Event struct {
	ID         string
	Type       string
	Version    int
	Key        string
	OccurredAt time.Time
	Payload    []byte
}

// Handler processes one event. Returning an error classified as retryable
// (see apperr) causes redelivery with backoff; any other error sends the event
// to the dead-letter path.
type Handler func(ctx context.Context, e Event) error

// Publisher publishes events to a topic.
type Publisher interface {
	Publish(ctx context.Context, topic string, e Event) error
}

// Subscriber registers handlers for a topic.
type Subscriber interface {
	Subscribe(topic string, h Handler) (Subscription, error)
}

// Subscription is a registered handler. Closing it stops delivery.
type Subscription interface {
	Close() error
}

// Bus combines publishing and subscribing and can be shut down.
type Bus interface {
	Publisher
	Subscriber
	Close() error
}
