-- Schema tests for migrations/0008_alert_rules.up.sql
-- Run: psql -v ON_ERROR_STOP=1 -f test/db/alert_rules_schema_test.sql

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

INSERT INTO stations (id, code, name, village, district, state, created_at)
VALUES ('018f0000-0000-7000-8000-0000000000d1', 'TANZILRULE01', 'Rule One', 'V', 'D', 'S', '2026-12-01T00:00:00Z');

INSERT INTO alert_rules (station_id, metric, direction, warning_limit, updated_at, updated_by)
VALUES ('018f0000-0000-7000-8000-0000000000d1', 'temperature_c', 'above', 35, now(), 'admin-1');

INSERT INTO alert_rules (station_id, metric, direction, disabled, updated_at, updated_by)
VALUES ('018f0000-0000-7000-8000-0000000000d1', 'battery_v', 'below', true, now(), 'admin-1');

INSERT INTO alert_rules (station_id, metric, direction, hysteresis, updated_at, updated_by)
VALUES ('018f0000-0000-7000-8000-0000000000d1', 'temperature_c', 'below', 2, now(), 'admin-1');

INSERT INTO alert_rules (station_id, metric, direction, critical_limit, warning_limit, updated_at, updated_by)
VALUES ('018f0000-0000-7000-8000-0000000000d1', 'humidity_pct', 'below', 10, 30, now(), 'admin-1');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'temperature_c', 'above', 36, now(), 'admin-1')$q$,
    'two rows for one station, metric and direction');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'sideways', 36, now(), 'admin-1')$q$,
    'unknown direction');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'above', 'NaN', now(), 'admin-1')$q$,
    'a limit that is not a number');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'above', 1e10, now(), 'admin-1')$q$,
    'a limit out of range');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, hysteresis, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'above', -1, now(), 'admin-1')$q$,
    'negative hysteresis');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'above', now(), 'admin-1')$q$,
    'a row that neither disables the rule nor sets anything');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, critical_limit, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'below', 20, 10, now(), 'admin-1')$q$,
    'below: critical above warning');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, critical_limit, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'above', 10, 20, now(), 'admin-1')$q$,
    'above: critical below warning');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000d1', 'rain_mm', 'above', 5, now(), '')$q$,
    'nobody who made the change');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO alert_rules (station_id, metric, direction, warning_limit, updated_at, updated_by)
       VALUES ('018f0000-0000-7000-8000-0000000000ff', 'rain_mm', 'above', 5, now(), 'admin-1')$q$,
    'a rule for an unknown station');

ROLLBACK;

SELECT 'alert rules schema tests passed' AS result;
