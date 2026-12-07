package ingestion

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// DeadLetterEntry is a message that could not be accepted, kept with its
// payload so it can be inspected and replayed once the cause is fixed.
type DeadLetterEntry struct {
	// At is when the message was given up on.
	At time.Time

	// Topic is the MQTT topic the message arrived on.
	Topic string

	// Payload is the raw message.
	Payload []byte

	// Code is the stable error code that explains the rejection.
	Code string

	// Reason is a short human-readable explanation.
	Reason string
}

// DeadLetter stores messages that could not be accepted. Put must only
// return nil once the entry is safe: the message is acknowledged afterwards.
type DeadLetter interface {
	Put(ctx context.Context, e DeadLetterEntry) error
}

// MemoryDeadLetter keeps entries in memory, for tests.
type MemoryDeadLetter struct {
	mu      sync.Mutex
	limit   int
	entries []DeadLetterEntry
}

var _ DeadLetter = (*MemoryDeadLetter)(nil)

// NewMemoryDeadLetter creates a store that holds at most limit entries.
func NewMemoryDeadLetter(limit int) *MemoryDeadLetter {
	return &MemoryDeadLetter{limit: limit}
}

// Put stores an entry, or fails when the store is full.
func (m *MemoryDeadLetter) Put(_ context.Context, e DeadLetterEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) >= m.limit {
		return apperr.New(apperr.KindUnavailable, "dead_letter_full", "dead-letter store is full")
	}
	e.Payload = append([]byte(nil), e.Payload...)
	m.entries = append(m.entries, e)
	return nil
}

// Entries returns a copy of the stored entries.
func (m *MemoryDeadLetter) Entries() []DeadLetterEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]DeadLetterEntry(nil), m.entries...)
}

// LogDeadLetter writes rejected messages to the log, with a shortened
// payload. It cannot replay them; a durable store replaces it later.
type LogDeadLetter struct {
	log *slog.Logger
}

var _ DeadLetter = (*LogDeadLetter)(nil)

// NewLogDeadLetter creates a LogDeadLetter. A nil logger uses slog.Default().
func NewLogDeadLetter(logger *slog.Logger) *LogDeadLetter {
	if logger == nil {
		logger = slog.Default()
	}
	return &LogDeadLetter{log: logger}
}

// Put logs the entry.
func (l *LogDeadLetter) Put(ctx context.Context, e DeadLetterEntry) error {
	payload := e.Payload
	if len(payload) > 512 {
		payload = payload[:512]
	}
	l.log.ErrorContext(ctx, "message moved to dead letter",
		"topic", e.Topic, "code", e.Code, "reason", e.Reason, "payload", string(payload))
	return nil
}
