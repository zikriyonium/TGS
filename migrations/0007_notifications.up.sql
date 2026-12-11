-- 0007_notifications (up)
-- Push notifications are built from alert events. Each (event, token) pair gets
-- its own row so that one phone failing never makes another receive a message twice.

BEGIN;

-- An event is processed once: it is either turned into notifications or skipped.
-- This replaces the delivered_at column of 0006, which was never used.
ALTER TABLE alert_events ADD COLUMN fanned_out_at timestamptz;
ALTER TABLE alert_events DROP COLUMN delivered_at;

CREATE INDEX alert_events_unprocessed_idx ON alert_events (id) WHERE fanned_out_at IS NULL AND NOT simulated;

CREATE TABLE notifications (
    id              bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id        bigint NOT NULL REFERENCES alert_events (id),
    push_token_id   uuid NOT NULL REFERENCES push_tokens (id) ON DELETE CASCADE,
    status          text NOT NULL DEFAULT 'pending',
    attempts        integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL,
    last_error      text,
    created_at      timestamptz NOT NULL,
    finished_at     timestamptz,
    CONSTRAINT notifications_status_valid CHECK (status IN ('pending', 'sent', 'failed')),
    CONSTRAINT notifications_attempts_valid CHECK (attempts >= 0),
    CONSTRAINT notifications_finished_consistent CHECK ((status = 'pending') = (finished_at IS NULL)),
    CONSTRAINT notifications_last_error_valid CHECK (last_error IS NULL OR char_length(last_error) <= 200)
);

CREATE UNIQUE INDEX notifications_event_token_unique ON notifications (event_id, push_token_id);

CREATE INDEX notifications_due_idx ON notifications (next_attempt_at) WHERE status = 'pending';

COMMENT ON TABLE notifications IS 'One push notification to one device token. Deleting the token deletes its notifications.';

COMMIT;
