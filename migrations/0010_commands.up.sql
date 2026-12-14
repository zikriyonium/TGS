-- 0010_commands (up)
-- Commands from the backend to devices, and the per-device counter that
-- numbers them.

BEGIN;

CREATE TABLE device_command_counters (
    device_id text PRIMARY KEY REFERENCES devices (device_id),
    last_seq  bigint NOT NULL,
    CONSTRAINT device_command_counters_seq_valid CHECK (last_seq >= 1)
);

CREATE TABLE device_commands (
    row_id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    id              uuid NOT NULL DEFAULT gen_random_uuid(),
    device_id       text NOT NULL REFERENCES devices (device_id),
    station_id      uuid NOT NULL REFERENCES stations (id),
    seq             bigint NOT NULL,
    type            text NOT NULL,
    params          jsonb NOT NULL DEFAULT '{}'::jsonb,
    status          text NOT NULL DEFAULT 'pending',
    created_by      text NOT NULL,
    created_at      timestamptz NOT NULL,
    expires_at      timestamptz NOT NULL,
    sent_at         timestamptz,
    attempts        integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL,
    acked_at        timestamptz,
    detail          text,
    CONSTRAINT device_commands_seq_valid CHECK (seq >= 1),
    CONSTRAINT device_commands_type_valid CHECK (type IN ('set_sampling_interval', 'reboot', 'sync_clock', 'set_maintenance')),
    CONSTRAINT device_commands_params_valid CHECK (jsonb_typeof(params) = 'object'),
    CONSTRAINT device_commands_status_valid CHECK (status IN ('pending', 'sent', 'acked', 'rejected', 'failed', 'expired', 'cancelled')),
    CONSTRAINT device_commands_created_by_valid CHECK (char_length(created_by) BETWEEN 1 AND 255),
    CONSTRAINT device_commands_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT device_commands_attempts_valid CHECK (attempts >= 0),
    CONSTRAINT device_commands_acked_valid CHECK (acked_at IS NULL OR status IN ('acked', 'rejected', 'failed')),
    CONSTRAINT device_commands_detail_valid CHECK (detail IS NULL OR char_length(detail) <= 200)
);

CREATE UNIQUE INDEX device_commands_id_unique ON device_commands (id);

CREATE UNIQUE INDEX device_commands_seq_unique ON device_commands (device_id, seq);

CREATE INDEX device_commands_station_idx ON device_commands (station_id, row_id DESC);

CREATE INDEX device_commands_due_idx ON device_commands (next_attempt_at) WHERE status IN ('pending', 'sent');

COMMENT ON TABLE device_commands IS 'Commands from the backend to devices; see api/mqtt/commands-v1.md.';

COMMIT;
