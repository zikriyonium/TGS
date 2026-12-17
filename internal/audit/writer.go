package audit

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// WriterConfig configures a Writer.
type WriterConfig struct {
	// Store receives the batches. Required.
	Store Store

	// Logger receives warnings about lost events. Use the logger that is not
	// wrapped by a Handler. Nil uses slog.Default().
	Logger *slog.Logger

	// QueueSize is how many events wait for the database before new ones are
	// dropped. Zero selects 10000.
	QueueSize int

	// BatchSize is how many events are written at once. Zero selects 100.
	BatchSize int

	// FlushEvery is how long events wait for a batch to fill up, and how long
	// to wait before writing again after a failure. Zero selects 1 second.
	FlushEvery time.Duration

	// CloseTimeout is how long Close keeps trying to write what is left. Zero
	// selects 5 seconds.
	CloseTimeout time.Duration
}

// WriterStats counts what a Writer has done.
type WriterStats struct {
	// Written is the number of events stored.
	Written int64

	// Dropped is the number of events that found the queue full or the writer
	// closed.
	Dropped int64

	// Invalid is the number of events that were refused because they are not
	// valid.
	Invalid int64

	// FailedBatches is the number of times writing a batch failed.
	FailedBatches int64

	// Lost is the number of events given up on: the database refused them for
	// good, or Close could not reach it in time.
	Lost int64
}

// Writer stores events in the background. Emit never blocks.
type Writer struct {
	cfg  WriterConfig
	ch   chan Event
	stop chan struct{}
	done chan struct{}
	once sync.Once

	written atomic.Int64
	dropped atomic.Int64
	invalid atomic.Int64
	failed  atomic.Int64
	lost    atomic.Int64

	warnMu   sync.Mutex
	lastWarn time.Time
}

var _ Sink = (*Writer)(nil)

// NewWriter creates a Writer and starts it.
func NewWriter(cfg WriterConfig) (*Writer, error) {
	if cfg.Store == nil {
		return nil, apperr.New(apperr.KindInvalid, "audit_config_invalid", "a store is required")
	}
	if cfg.QueueSize < 0 || cfg.BatchSize < 0 || cfg.FlushEvery < 0 || cfg.CloseTimeout < 0 {
		return nil, apperr.New(apperr.KindInvalid, "audit_config_invalid", "the queue size, batch size and times must not be negative")
	}
	if cfg.QueueSize == 0 {
		cfg.QueueSize = 10000
	}
	if cfg.BatchSize == 0 {
		cfg.BatchSize = 100
	}
	if cfg.FlushEvery == 0 {
		cfg.FlushEvery = time.Second
	}
	if cfg.CloseTimeout == 0 {
		cfg.CloseTimeout = 5 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	w := &Writer{
		cfg:  cfg,
		ch:   make(chan Event, cfg.QueueSize),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go w.run()
	return w, nil
}

// Emit queues an event. An event that is not valid, or that finds the queue
// full or the writer closed, is dropped and counted.
func (w *Writer) Emit(e Event) {
	if err := e.Validate(); err != nil {
		w.invalid.Add(1)
		return
	}
	select {
	case <-w.stop:
		w.dropped.Add(1)
		return
	default:
	}
	select {
	case w.ch <- e:
	default:
		n := w.dropped.Add(1)
		if n == 1 || n%1000 == 0 {
			w.cfg.Logger.Warn("the audit queue is full, events are being dropped", "dropped", n)
		}
	}
}

// Stats returns the counters.
func (w *Writer) Stats() WriterStats {
	return WriterStats{
		Written:       w.written.Load(),
		Dropped:       w.dropped.Load(),
		Invalid:       w.invalid.Load(),
		FailedBatches: w.failed.Load(),
		Lost:          w.lost.Load(),
	}
}

func (w *Writer) warnFailure(err error, size int) {
	w.warnMu.Lock()
	defer w.warnMu.Unlock()
	if time.Since(w.lastWarn) < 10*time.Second {
		return
	}
	w.lastWarn = time.Now()
	w.cfg.Logger.Warn("audit events could not be written, will try again", "events", size, "code", apperr.CodeOf(err))
}

// flush writes a batch. It returns what is left to write: nothing when the
// batch was stored or given up on, the whole batch when the database could not
// be reached.
func (w *Writer) flush(batch []Event) []Event {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := w.cfg.Store.Insert(ctx, batch)
	switch {
	case err == nil:
		w.written.Add(int64(len(batch)))
		return nil
	case apperr.KindOf(err) == apperr.KindInvalid || apperr.KindOf(err) == apperr.KindConflict:
		// Trying again would fail again: give the batch up instead of
		// blocking every later event.
		w.lost.Add(int64(len(batch)))
		w.cfg.Logger.Error("audit events were refused by the database and are lost", "events", len(batch), "code", apperr.CodeOf(err))
		return nil
	default:
		w.failed.Add(1)
		w.warnFailure(err, len(batch))
		return batch
	}
}

func (w *Writer) run() {
	defer close(w.done)
	ticker := time.NewTicker(w.cfg.FlushEvery)
	defer ticker.Stop()

	var batch []Event
	var nextTry time.Time
	try := func() {
		if len(batch) == 0 || time.Now().Before(nextTry) {
			return
		}
		batch = w.flush(batch)
		if batch != nil {
			nextTry = time.Now().Add(w.cfg.FlushEvery)
		} else {
			nextTry = time.Time{}
		}
	}

	for {
		// While the database cannot be reached, stop taking events from the
		// queue once the batch is as large as the queue: the queue then fills
		// up and Emit drops, so memory stays bounded.
		in := w.ch
		if len(batch) >= w.cfg.QueueSize {
			in = nil
		}

		select {
		case e := <-in:
			batch = append(batch, e)
			if len(batch) >= w.cfg.BatchSize {
				try()
			}
		case <-ticker.C:
			try()
		case <-w.stop:
			w.finish(batch)
			return
		}
	}
}

// finish writes what is left, trying until CloseTimeout has passed.
func (w *Writer) finish(batch []Event) {
	for {
		select {
		case e := <-w.ch:
			batch = append(batch, e)
			continue
		default:
		}
		break
	}

	deadline := time.Now().Add(w.cfg.CloseTimeout)
	for len(batch) > 0 {
		batch = w.flush(batch)
		if len(batch) == 0 {
			return
		}
		if time.Now().After(deadline) {
			w.lost.Add(int64(len(batch)))
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Close stops the writer and writes what is left. It returns an error when
// ctx ends first or when events could not be written.
func (w *Writer) Close(ctx context.Context) error {
	w.once.Do(func() { close(w.stop) })

	select {
	case <-w.done:
	case <-ctx.Done():
		return apperr.New(apperr.KindUnavailable, "audit_close_timeout", "the audit writer did not finish in time")
	}
	if lost := w.lost.Load(); lost > 0 {
		return apperr.New(apperr.KindUnavailable, "audit_events_lost", fmt.Sprintf("%d audit events could not be written", lost))
	}
	return nil
}
