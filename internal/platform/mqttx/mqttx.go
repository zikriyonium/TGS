// Package mqttx wraps the Eclipse Paho MQTT client for the backend.
//
// Messages are acknowledged only after the handler has returned nil, so a
// message is never lost because the process stopped half-way. A handler error
// leaves the message unacknowledged; the broker redelivers it after a
// reconnect.
package mqttx

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const defaultKeepAlive = 30 * time.Second

const defaultConnectTimeout = 10 * time.Second

// Handler processes one received message. Returning nil acknowledges it.
type Handler = func(ctx context.Context, topic string, payload []byte) error

// Options configures Connect.
type Options struct {
	// BrokerURL is the broker address, for example tcp://host:1883 or
	// ssl://host:8883.
	BrokerURL string

	// ClientID identifies the client to the broker. With CleanSession false
	// the broker keeps the subscriptions and queues QoS 1 messages while the
	// client is away, so the ID must be stable.
	ClientID string

	// Username and Password are optional broker credentials.
	Username string

	Password string

	// TLS configures a secure connection, including a client certificate.
	TLS *tls.Config

	// CleanSession discards session state at every connection.
	CleanSession bool

	// KeepAlive is the MQTT keep-alive interval. Zero selects 30 seconds.
	KeepAlive time.Duration

	// ConnectTimeout bounds the first connection attempt. Zero selects 10
	// seconds.
	ConnectTimeout time.Duration

	// Logger receives connection events. Nil uses slog.Default().
	Logger *slog.Logger
}

func (o Options) validate() error {
	if strings.TrimSpace(o.BrokerURL) == "" {
		return apperr.New(apperr.KindInvalid, "mqtt_config_invalid", "broker URL must not be empty")
	}
	if o.ClientID == "" || len(o.ClientID) > 128 {
		return apperr.New(apperr.KindInvalid, "mqtt_config_invalid", "client ID must be 1 to 128 characters")
	}
	if o.KeepAlive < 0 || o.ConnectTimeout < 0 {
		return apperr.New(apperr.KindInvalid, "mqtt_config_invalid", "durations must not be negative")
	}
	return nil
}

type subscription struct {
	filter  string
	qos     byte
	handler Handler
}

// Client is a connected MQTT client.
type Client struct {
	client mqtt.Client
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc

	mu   sync.Mutex
	subs []subscription
}

// Connect connects to the broker. After the first successful connection the
// client reconnects by itself and subscribes again.
func Connect(ctx context.Context, opts Options) (*Client, error) {
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if opts.KeepAlive == 0 {
		opts.KeepAlive = defaultKeepAlive
	}
	if opts.ConnectTimeout == 0 {
		opts.ConnectTimeout = defaultConnectTimeout
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	clientCtx, cancel := context.WithCancel(context.Background())
	c := &Client{log: logger, ctx: clientCtx, cancel: cancel}

	po := mqtt.NewClientOptions()
	po.AddBroker(opts.BrokerURL)
	po.SetClientID(opts.ClientID)
	po.SetCleanSession(opts.CleanSession)
	po.SetKeepAlive(opts.KeepAlive)
	po.SetConnectTimeout(opts.ConnectTimeout)
	po.SetAutoReconnect(true)
	po.SetMaxReconnectInterval(30 * time.Second)
	po.SetConnectRetry(false)
	po.SetOrderMatters(true)
	po.SetAutoAckDisabled(true)
	if opts.Username != "" {
		po.SetUsername(opts.Username)
		po.SetPassword(opts.Password)
	}
	if opts.TLS != nil {
		po.SetTLSConfig(opts.TLS)
	}
	po.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
		logger.Warn("mqtt connection lost", "error", err)
	})
	po.SetOnConnectHandler(func(client mqtt.Client) {
		logger.Info("mqtt connected")
		c.resubscribe(client)
	})
	c.client = mqtt.NewClient(po)

	waitCtx, waitCancel := context.WithTimeout(ctx, opts.ConnectTimeout+5*time.Second)
	defer waitCancel()
	if err := wait(waitCtx, c.client.Connect()); err != nil {
		cancel()
		c.client.Disconnect(0)
		return nil, mapError("mqtt_connect_failed", "could not connect to the MQTT broker", err)
	}
	return c, nil
}

// Connected reports whether the client currently has a connection.
func (c *Client) Connected() bool {
	return c.client.IsConnectionOpen()
}

// Subscribe registers h for filter. The subscription is restored after every
// reconnect.
func (c *Client) Subscribe(filter string, qos byte, h Handler) error {
	if strings.TrimSpace(filter) == "" || h == nil || qos > 2 {
		return apperr.New(apperr.KindInvalid, "mqtt_subscribe_invalid", "filter, handler and QoS must be valid")
	}

	c.mu.Lock()
	c.subs = append(c.subs, subscription{filter: filter, qos: qos, handler: h})
	c.mu.Unlock()

	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	token := c.client.Subscribe(filter, qos, c.wrap(h))
	if err := wait(ctx, token); err != nil {
		return mapError("mqtt_subscribe_failed", "could not subscribe to the MQTT topic", err)
	}
	if st, ok := token.(*mqtt.SubscribeToken); ok {
		for _, granted := range st.Result() {
			if granted == 0x80 {
				return apperr.New(apperr.KindPermissionDenied, "mqtt_subscribe_refused", "the broker refused the subscription")
			}
		}
	}
	return nil
}

// Publish sends a message and waits until the broker has accepted it.
func (c *Client) Publish(ctx context.Context, topic string, qos byte, payload []byte) error {
	if strings.TrimSpace(topic) == "" || qos > 2 {
		return apperr.New(apperr.KindInvalid, "mqtt_publish_invalid", "topic and QoS must be valid")
	}
	if err := wait(ctx, c.client.Publish(topic, qos, false, payload)); err != nil {
		return mapError("mqtt_publish_failed", "could not publish the MQTT message", err)
	}
	return nil
}

// Close stops receiving and disconnects.
func (c *Client) Close() {
	c.cancel()
	c.client.Disconnect(250)
}

func (c *Client) wrap(h Handler) mqtt.MessageHandler {
	return func(_ mqtt.Client, m mqtt.Message) {
		if err := h(c.ctx, m.Topic(), m.Payload()); err != nil {
			c.log.Error("message not acknowledged", "topic", m.Topic(), "error", err)
			return
		}
		m.Ack()
	}
}

func (c *Client) resubscribe(client mqtt.Client) {
	c.mu.Lock()
	subs := append([]subscription(nil), c.subs...)
	c.mu.Unlock()

	for _, s := range subs {
		token := client.Subscribe(s.filter, s.qos, c.wrap(s.handler))
		go func(filter string) {
			if token.Wait() && token.Error() != nil {
				c.log.Error("could not subscribe again", "filter", filter, "error", token.Error())
			}
		}(s.filter)
	}
}

func wait(ctx context.Context, token mqtt.Token) error {
	select {
	case <-token.Done():
		return token.Error()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func mapError(code, msg string, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return apperr.Wrap(apperr.KindCanceled, code, msg, err)
	case errors.Is(err, context.DeadlineExceeded):
		return apperr.Wrap(apperr.KindTimeout, code, msg, err)
	default:
		return apperr.Wrap(apperr.KindUnavailable, code, msg, err)
	}
}
