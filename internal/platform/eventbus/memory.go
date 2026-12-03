package eventbus

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/retry"
)

const (
	defaultQueueSize      = 256
	defaultHandlerTimeout = 30 * time.Second
)

var defaultRetry = retry.Policy{
	MaxAttempts:  3,
	InitialDelay: 100 * time.Millisecond,
	MaxDelay:     5 * time.Second,
	Multiplier:   2,
}

// DeadLetterFunc is called when an event could not be handled successfully:
// the handler returned a non-retryable error, retries were exhausted, or the
// handler panicked.
type DeadLetterFunc func(topic string, e Event, err error)

// Options configures Memory. Zero values select safe defaults.
type Options struct {
	QueueSize      int
	HandlerTimeout time.Duration
	Retry          retry.Policy
	DeadLetter     DeadLetterFunc
	Logger         *slog.Logger
}

// Memory is an in-process Bus.
//
// Semantics:
//   - Every subscription gets its own bounded queue and its own goroutine, so
//     events are delivered to one subscription strictly in publish order.
//   - Publish blocks while a subscriber queue is full (back-pressure) and
//     returns when ctx ends. Events published to a topic without subscribers
//     are dropped.
//   - Delivery is at-least-once: retryable failures are redelivered, so
//     handlers must be idempotent (use Event.ID).
//   - A handler must not call Close on its own subscription or on the bus.
//   - Memory is not durable. It is meant for a single process, tests and the
//     simulator, not as the production transport between processes.
type Memory struct {
	opts Options
	pub  sync.WaitGroup

	mu     sync.RWMutex
	closed bool
	subs   map[string][]*subscription
}

var _ Bus = (*Memory)(nil)

// NewMemory creates an in-memory bus.
func NewMemory(opts Options) (*Memory, error) {
	if opts.QueueSize <= 0 {
		opts.QueueSize = defaultQueueSize
	}
	if opts.HandlerTimeout <= 0 {
		opts.HandlerTimeout = defaultHandlerTimeout
	}
	if opts.Retry.MaxAttempts == 0 {
		opts.Retry = defaultRetry
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if err := opts.Retry.Validate(); err != nil {
		return nil, err
	}
	return &Memory{opts: opts, subs: make(map[string][]*subscription)}, nil
}

// Publish delivers e to every current subscriber of topic.
func (m *Memory) Publish(ctx context.Context, topic string, e Event) error {
	if topic == "" {
		return apperr.New(apperr.KindInvalid, "event_topic_empty", "event topic must not be empty")
	}
	if e.ID == "" || e.Type == "" {
		return apperr.New(apperr.KindInvalid, "event_invalid", "event ID and type must not be empty")
	}

	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return apperr.New(apperr.KindUnavailable, "eventbus_closed", "event bus is closed")
	}
	subs := append([]*subscription(nil), m.subs[topic]...)
	m.pub.Add(1)
	m.mu.RUnlock()
	defer m.pub.Done()

	for _, s := range subs {
		select {
		case s.queue <- e:
		case <-s.quit:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Subscribe registers h for topic.
func (m *Memory) Subscribe(topic string, h Handler) (Subscription, error) {
	if topic == "" {
		return nil, apperr.New(apperr.KindInvalid, "event_topic_empty", "event topic must not be empty")
	}
	if h == nil {
		return nil, apperr.New(apperr.KindInvalid, "event_handler_nil", "event handler must not be nil")
	}

	s := &subscription{
		bus:     m,
		topic:   topic,
		handler: h,
		queue:   make(chan Event, m.opts.QueueSize),
		quit:    make(chan struct{}),
		stopped: make(chan struct{}),
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, apperr.New(apperr.KindUnavailable, "eventbus_closed", "event bus is closed")
	}
	m.subs[topic] = append(m.subs[topic], s)
	m.mu.Unlock()

	go s.run()
	return s, nil
}

// Close stops accepting events, waits for in-flight publishes, lets every
// subscriber finish the events already queued, and then returns. It is safe
// to call more than once.
func (m *Memory) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	var all []*subscription
	for _, list := range m.subs {
		all = append(all, list...)
	}
	m.subs = make(map[string][]*subscription)
	m.mu.Unlock()

	m.pub.Wait()
	for _, s := range all {
		s.signalQuit()
	}
	for _, s := range all {
		<-s.stopped
	}
	return nil
}

func (m *Memory) remove(s *subscription) {
	m.mu.Lock()
	defer m.mu.Unlock()

	list := m.subs[s.topic]
	for i, cur := range list {
		if cur == s {
			m.subs[s.topic] = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(m.subs[s.topic]) == 0 {
		delete(m.subs, s.topic)
	}
}

type subscription struct {
	bus     *Memory
	topic   string
	handler Handler
	queue   chan Event
	quit    chan struct{}
	stopped chan struct{}
	once    sync.Once
}

// Close stops delivery to this subscription. Events still queued for it are
// handled first; new events are no longer delivered. It returns after the
// subscription's goroutine has exited.
func (s *subscription) Close() error {
	s.bus.remove(s)
	s.signalQuit()
	<-s.stopped
	return nil
}

func (s *subscription) signalQuit() {
	s.once.Do(func() { close(s.quit) })
}

func (s *subscription) run() {
	defer close(s.stopped)
	for {
		select {
		case e := <-s.queue:
			s.deliver(e)
		case <-s.quit:
			for {
				select {
				case e := <-s.queue:
					s.deliver(e)
				default:
					return
				}
			}
		}
	}
}

func (s *subscription) deliver(e Event) {
	o := s.bus.opts
	err := retry.Do(context.Background(), o.Retry, func(ctx context.Context) error {
		hctx, cancel := context.WithTimeout(ctx, o.HandlerTimeout)
		defer cancel()
		return safeCall(hctx, s.handler, e)
	})
	if err == nil {
		return
	}

	if o.DeadLetter != nil {
		o.DeadLetter(s.topic, e, err)
		return
	}
	o.Logger.Error("event moved to dead letter",
		"topic", s.topic,
		"event_id", e.ID,
		"event_type", e.Type,
		"error", err,
	)
}

func safeCall(ctx context.Context, h Handler, e Event) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = apperr.New(apperr.KindInternal, "handler_panic", fmt.Sprintf("event handler panicked: %v", r))
		}
	}()
	return h(ctx, e)
}
