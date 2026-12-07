package simulation

import (
	"context"

	"github.com/zikriyonium/TGS/internal/gateways"
	"github.com/zikriyonium/TGS/internal/ingestion"
)

// Publisher sends MQTT messages. The mqttx client implements it.
type Publisher interface {
	Publish(ctx context.Context, topic string, qos byte, payload []byte) error
}

// TopicFor returns the topic a delivery is published to: through its gateway
// when it has one, directly otherwise.
func TopicFor(d Delivery) string {
	if d.Gateway != "" {
		return ingestion.GatewayTelemetryTopic(gateways.GatewayID(d.Gateway), d.Sample.Key.Device)
	}
	return ingestion.TelemetryTopic(d.Sample.Key.Device)
}

// PublishAll publishes every delivery, in arrival order, at QoS 1. It returns
// how many messages were accepted by the broker.
func PublishAll(ctx context.Context, pub Publisher, res Result) (int, error) {
	for i, d := range res.Deliveries {
		payload, err := ingestion.EncodeTelemetry(d.Sample)
		if err != nil {
			return i, err
		}
		if err := pub.Publish(ctx, TopicFor(d), 1, payload); err != nil {
			return i, err
		}
	}
	return len(res.Deliveries), nil
}
