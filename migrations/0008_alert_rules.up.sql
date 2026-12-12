-- 0008_alert_rules (up)
-- Per-station changes to the default alert rules. A row replaces what it
-- gives and keeps the rest of the default; "disabled" switches the rule off for
-- that station.

BEGIN;

CREATE TABLE alert_rules (
    station_id     uuid NOT NULL REFERENCES stations (id),
    metric         text NOT NULL,
    direction      text NOT NULL,
    disabled       boolean NOT NULL DEFAULT false,
    critical_limit double precision,
    warning_limit  double precision,
    hysteresis     double precision,
    updated_at     timestamptz NOT NULL,
    updated_by     text NOT NULL,
    PRIMARY KEY (station_id, metric, direction),
    CONSTRAINT alert_rules_metric_valid CHECK (char_length(metric) BETWEEN 1 AND 64),
    CONSTRAINT alert_rules_direction_valid CHECK (direction IN ('below', 'above')),
    CONSTRAINT alert_rules_limits_valid CHECK (
        (critical_limit IS NULL OR critical_limit BETWEEN -1e9 AND 1e9)
        AND (warning_limit IS NULL OR warning_limit BETWEEN -1e9 AND 1e9)
        AND (hysteresis IS NULL OR hysteresis BETWEEN 0 AND 1e9)
    ),
    CONSTRAINT alert_rules_something_set CHECK (
        disabled OR critical_limit IS NOT NULL OR warning_limit IS NOT NULL OR hysteresis IS NOT NULL
    ),
    CONSTRAINT alert_rules_order_valid CHECK (
        critical_limit IS NULL OR warning_limit IS NULL
        OR (direction = 'below' AND critical_limit < warning_limit)
        OR (direction = 'above' AND critical_limit > warning_limit)
    ),
    CONSTRAINT alert_rules_updated_by_valid CHECK (char_length(updated_by) BETWEEN 1 AND 255)
);

COMMENT ON TABLE alert_rules IS 'Per-station changes to the default alert rules (see internal/alerts).';

COMMIT;
