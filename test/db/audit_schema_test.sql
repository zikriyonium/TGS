-- Schema tests for migrations/0011_audit.up.sql
-- Run: psql -v ON_ERROR_STOP=1 -f test/db/audit_schema_test.sql

BEGIN;

CREATE FUNCTION pg_temp.expect_fail(stmt text, label text) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE stmt;
    RAISE EXCEPTION 'expected a failure but the statement succeeded: %', label;
EXCEPTION
    WHEN check_violation OR unique_violation OR foreign_key_violation OR not_null_violation OR integrity_constraint_violation THEN
        NULL;
END;
$$;

INSERT INTO audit_events (occurred_at, source, action, actor, station_id, subject, device_id, target, details)
VALUES ('2026-12-06T10:00:00Z', 'api', 'station_created', 'admin-sub', '018f0000-0000-7000-8000-0000000000aa',
        NULL, NULL, NULL, '{"code": "TANZILREOTI"}');

INSERT INTO audit_events (occurred_at, source, action) VALUES ('2026-12-06T10:01:00Z', 'worker', 'command_answered');

DO $$
BEGIN
    IF (SELECT count(*) FROM audit_events) <> 2 THEN
        RAISE EXCEPTION 'two events were inserted';
    END IF;
    IF (SELECT details FROM audit_events WHERE action = 'command_answered') <> '{}'::jsonb THEN
        RAISE EXCEPTION 'details default to an empty object';
    END IF;
END;
$$;

SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action) VALUES (now(), 'api', 'Bad Action')$q$, 'an action that is not snake case');
SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action) VALUES (now(), 'API', 'x')$q$, 'an upper-case source');
SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action) VALUES (now(), 'api', repeat('a', 65))$q$, 'an action longer than 64');
SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action, actor) VALUES (now(), 'api', 'x', '')$q$, 'an empty actor');
SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action, target) VALUES (now(), 'api', 'x', repeat('t', 201))$q$, 'a target longer than 200');
SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action, details) VALUES (now(), 'api', 'x', '[1]')$q$, 'details that are not an object');
SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action, details) VALUES (now(), 'api', 'x', jsonb_build_object('k', repeat('v', 5000)))$q$, 'details larger than 4 KB');
SELECT pg_temp.expect_fail($q$INSERT INTO audit_events (occurred_at, source, action, station_id) VALUES (now(), 'api', 'x', NULL), (NULL, 'api', 'x', NULL)$q$, 'an event without a time');

-- Nothing can be changed or removed, except by the retention job.
SELECT pg_temp.expect_fail($q$UPDATE audit_events SET actor = 'someone-else'$q$, 'changing an event');
SELECT pg_temp.expect_fail($q$DELETE FROM audit_events$q$, 'deleting an event');
SELECT pg_temp.expect_fail($q$TRUNCATE audit_events$q$, 'truncating the table');

SELECT set_config('tgs.audit_purge', 'on', true);
DELETE FROM audit_events WHERE occurred_at < '2026-12-06T10:00:30Z';

DO $$
BEGIN
    IF (SELECT count(*) FROM audit_events) <> 1 THEN
        RAISE EXCEPTION 'the retention job must be able to delete old events';
    END IF;
END;
$$;

SELECT set_config('tgs.audit_purge', 'off', true);
SELECT pg_temp.expect_fail($q$DELETE FROM audit_events$q$, 'deleting after the retention switch is off again');

ROLLBACK;

SELECT 'audit schema tests passed' AS result;
