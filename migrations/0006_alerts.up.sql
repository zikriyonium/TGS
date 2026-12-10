-- 0006_alerts (up)
-- Alerts raised by the backend when a measurement crosses its limit, and the
-- events (raised, escalated, ...) that notifications will be built from.

BEGIN;

CREATE TABLE alerts (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    station_id      uuid NOT NULL REFERENCES stations (id),
    device_id       text NOT NULL REFERENCES devices (device_id),
    metric          text NOT NULL,
    direction       text NOT NULL,
    severity        text NOT NULL,
    value           double precision NOT NULL,
    limit_value     double precision NOT NULL,
    simulated       boolean NOT NULL,
    raised_at       timestamptz NOT NULL,
    updated_at      timestamptz NOT NULL,
    cleared_at      timestamptz,
    acknowledged_at timestamptz,
    acknowledged_by text,
    CONSTRAINT alerts_metric_valid CHECK (char_length(metric) BETWEEN 1 AND 64),
    CONSTRAINT alerts_direction_valid CHECK (direction IN ('below', 'above')),
    CONSTRAINT alerts_severity_valid CHECK (severity IN ('info', 'warning', 'critical')),
    CONSTRAINT alerts_value_finite CHECK (value BETWEEN -1e300 AND 1e300),
    CONSTRAINT alerts_limit_finite CHECK (limit_value BETWEEN -1e300 AND 1e300),
    CONSTRAINT alerts_cleared_after_raised CHECK (cleared_at IS NULL OR cleared_at >= raised_at),
    CONSTRAINT alerts_ack_consistent CHECK ((acknowledged_at IS NULL) = (acknowledged_by IS NULL)),
    CONSTRAINT alerts_acknowledged_by_valid CHECK (acknowledged_by IS NULL OR char_length(acknowledged_by) BETWEEN 1 AND 255)
);

-- One open alert per station, metric and direction.
CREATE UNIQUE INDEX alerts_open_unique ON alerts (station_id, metric, direction) WHERE cleared_at IS NULL;

-- raised_at of a station's alerts is strictly increasing, so it can be used as
-- a pagination cursor without skipping alerts.
CREATE UNIQUE INDEX alerts_station_raised_unique ON alerts (station_id, raised_at);

COMMENT ON TABLE alerts IS 'Alerts raised when a measurement crosses its limit. A cleared alert stays as history.';

CREATE TABLE alert_events (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    alert_id     uuid NOT NULL REFERENCES alerts (id),
    kind         text NOT NULL,
    severity     text NOT NULL,
    value        double precision NOT NULL,
    simulated    boolean NOT NULL,
    occurred_at  timestamptz NOT NULL,
    delivered_at timestamptz,
    CONSTRAINT alert_events_kind_valid CHECK (kind IN ('raised', 'escalated', 'deescalated', 'cleared', 'acknowledged')),
    CONSTRAINT alert_events_severity_valid CHECK (severity IN ('info', 'warning', 'critical')),
    CONSTRAINT alert_events_value_finite CHECK (value BETWEEN -1e300 AND 1e300)
);

CREATE INDEX alert_events_alert_idx ON alert_events (alert_id);

-- Notifications are built from events of real devices that were not delivered yet.
CREATE INDEX alert_events_pending_idx ON alert_events (id) WHERE delivered_at IS NULL AND NOT simulated;

COMMENT ON TABLE alert_events IS 'What happened to an alert, in order. delivered_at is set by the notification sender.';

COMMIT;
