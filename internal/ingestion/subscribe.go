package ingestion

import "context"

// Subscriber is the part of an MQTT client that Subscribe needs.
type Subscriber interface {
	Subscribe(filter string, qos byte, h func(ctx context.Context, topic string, payload []byte) error) error
}

// Subscribe connects a Processor to the telemetry topics, at QoS 1.
func Subscribe(sub Subscriber, p *Processor) error {
	for _, filter := range []string{DeviceTelemetryFilter, GatewayTelemetryFilter} {
		if err := sub.Subscribe(filter, 1, p.Handle); err != nil {
			return err
		}
	}
	return nil
}
