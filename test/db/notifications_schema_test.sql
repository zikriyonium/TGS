-- Schema tests for migrations/0007_notifications.up.sql
-- Run: psql -v ON_ERROR_STOP=1 -f test/db/notifications_schema_test.sql

BEGIN;

CREATE FUNCTION pg_temp.expect_fail(stmt text, label text) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE stmt;
    RAISE EXCEPTION 'expected a constraint failure but the statement succeeded: %', label;
EXCEPTION
    WHEN check_violation OR unique_violation OR foreign_key_violation OR not_null_violation THEN
        NULL;
END;
$$;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'alert_events' AND column_name = 'delivered_at') THEN
        RAISE EXCEPTION 'alert_events.delivered_at must be gone';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'alert_events' AND column_name = 'fanned_out_at') THEN
        RAISE EXCEPTION 'alert_events.fanned_out_at must exist';
    END IF;
END;
$$;

INSERT INTO stations (id, code, name, village, district, state, created_at)
VALUES ('018f0000-0000-7000-8000-0000000000c1', 'TANZILNOTE01', 'Note One', 'V', 'D', 'S', '2026-12-01T00:00:00Z');

INSERT INTO devices (device_id, simulated) VALUES ('ESP32-S3-NOTE-0001', false);

INSERT INTO alerts (station_id, device_id, metric, direction, severity, value, limit_value, simulated, raised_at, updated_at)
VALUES ('018f0000-0000-7000-8000-0000000000c1', 'ESP32-S3-NOTE-0001', 'battery_v', 'below', 'warning', 3.5, 3.6, false,
        '2026-12-06T10:00:00Z', '2026-12-06T10:00:00Z');

INSERT INTO alert_events (alert_id, kind, severity, value, simulated, occurred_at)
SELECT id, 'raised', severity, value, simulated, raised_at FROM alerts;

INSERT INTO push_tokens (subject, platform, token, token_sha256)
VALUES ('user-n1', 'android', 'note-token-1', sha256(convert_to('note-token-1', 'UTF8')));

INSERT INTO notifications (event_id, push_token_id, next_attempt_at, created_at)
SELECT e.id, t.id, '2026-12-06T10:00:00Z', '2026-12-06T10:00:00Z' FROM alert_events e, push_tokens t WHERE t.subject = 'user-n1';

DO $$
BEGIN
    IF (SELECT status FROM notifications LIMIT 1) <> 'pending' THEN
        RAISE EXCEPTION 'a new notification must be pending';
    END IF;
    IF (SELECT attempts FROM notifications LIMIT 1) <> 0 THEN
        RAISE EXCEPTION 'a new notification has no attempts yet';
    END IF;
END;
$$;

SELECT pg_temp.expect_fail(
    $q$INSERT INTO notifications (event_id, push_token_id, next_attempt_at, created_at)
       SELECT e.id, t.id, now(), now() FROM alert_events e, push_tokens t WHERE t.subject = 'user-n1'$q$,
    'the same event and token twice');

SELECT pg_temp.expect_fail(
    $q$UPDATE notifications SET status = 'queued'$q$, 'unknown status');
SELECT pg_temp.expect_fail(
    $q$UPDATE notifications SET status = 'sent'$q$, 'a finished notification without a finish time');
SELECT pg_temp.expect_fail(
    $q$UPDATE notifications SET finished_at = now()$q$, 'a pending notification with a finish time');
SELECT pg_temp.expect_fail(
    $q$UPDATE notifications SET attempts = -1$q$, 'negative attempts');
SELECT pg_temp.expect_fail(
    $q$UPDATE notifications SET last_error = repeat('e', 201)$q$, 'an error text longer than 200 characters');
SELECT pg_temp.expect_fail(
    $q$INSERT INTO notifications (event_id, push_token_id, next_attempt_at, created_at)
       SELECT 999999999, t.id, now(), now() FROM push_tokens t WHERE t.subject = 'user-n1'$q$,
    'a notification of an unknown event');
SELECT pg_temp.expect_fail(
    $q$INSERT INTO notifications (event_id, push_token_id, next_attempt_at, created_at)
       SELECT e.id, '00000000-0000-0000-0000-000000000000', now(), now() FROM alert_events e$q$,
    'a notification for an unknown token');

UPDATE notifications SET status = 'sent', attempts = 1, finished_at = now();

-- Removing a token removes its notifications.
DELETE FROM push_tokens WHERE subject = 'user-n1';

DO $$
BEGIN
    IF (SELECT count(*) FROM notifications) <> 0 THEN
        RAISE EXCEPTION 'deleting a push token must delete its notifications';
    END IF;
END;
$$;

ROLLBACK;

SELECT 'notifications schema tests passed' AS result;
