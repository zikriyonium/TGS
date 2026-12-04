-- Schema tests for migrations/0002_telemetry.up.sql
-- Run: psql -v ON_ERROR_STOP=1 -f test/db/telemetry_schema_test.sql
-- Everything runs inside a transaction that is rolled back at the end.

BEGIN;

-- Prove that nothing depends on the session time zone.
SET LOCAL TIME ZONE 'America/New_York';

CREATE FUNCTION pg_temp.expect_fail(stmt text, label text) RETURNS void
LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE stmt;
    RAISE EXCEPTION 'expected a constraint failure but the statement succeeded: %', label;
EXCEPTION
    WHEN check_violation OR unique_violation OR exclusion_violation OR foreign_key_violation THEN
        NULL;
END;
$$;

-- Inserts one sample of device TELEMETRY001 with only a temperature value.
CREATE FUNCTION pg_temp.put(
    p_boot bigint,
    p_seq bigint,
    p_received timestamptz,
    p_temp double precision,
    p_faulted text[] DEFAULT '{}'
) RETURNS boolean
LANGUAGE sql AS $$
    SELECT insert_telemetry_sample(
        'ESP32-S3-202611-15-TELEMETRY001', p_boot, p_seq,
        p_received - interval '1 second', p_received, true, 0, false,
        p_temp, NULL, NULL, NULL, NULL, NULL, NULL, p_faulted
    );
$$;

CREATE FUNCTION pg_temp.agg(
    p_granularity text,
    p_start timestamptz,
    p_end timestamptz,
    p_count integer,
    p_expected integer,
    p_completeness double precision
) RETURNS void
LANGUAGE sql AS $$
    INSERT INTO telemetry_aggregates (
        device_id, granularity, window_start, window_end,
        sample_count, expected_count, completeness, partial, simulated
    ) VALUES (
        'ESP32-S3-202611-15-TELEMETRY001', p_granularity, p_start, p_end,
        p_count, p_expected, p_completeness, false, false
    );
$$;

INSERT INTO devices (device_id) VALUES
    ('ESP32-S3-202611-15-TELEMETRY001'),
    ('ESP32-S3-202611-15-TELEMETRY002');

-- --------------------------------------------------------------- partitions

DO $$
DECLARE
    n integer;
BEGIN
    n := ensure_telemetry_partitions(date '2026-12-01', 5);
    IF n <> 5 THEN
        RAISE EXCEPTION 'expected 5 new partitions, got %', n;
    END IF;

    n := ensure_telemetry_partitions(date '2026-12-01', 5);
    IF n <> 0 THEN
        RAISE EXCEPTION 'a second call must create nothing, got %', n;
    END IF;

    n := ensure_telemetry_partitions(date '2026-12-04', 4);
    IF n <> 2 THEN
        RAISE EXCEPTION 'overlapping call must create only the 2 missing partitions, got %', n;
    END IF;
END;
$$;

SELECT pg_temp.expect_fail($q$SELECT ensure_telemetry_partitions(date '2026-12-01', 0)$q$, 'zero days');
SELECT pg_temp.expect_fail($q$SELECT ensure_telemetry_partitions(date '2026-12-01', 400)$q$, 'too many days');

-- ------------------------------------------------------------ insert function

DO $$
BEGIN
    IF NOT pg_temp.put(1, 1, '2026-12-03T10:00:01Z', 27.5) THEN
        RAISE EXCEPTION 'the first insert must succeed';
    END IF;
    IF pg_temp.put(1, 1, '2026-12-04T10:00:01Z', 99) THEN
        RAISE EXCEPTION 'a redelivery on another day must be reported as a duplicate';
    END IF;
    IF NOT pg_temp.put(1, 2, '2026-12-03T10:00:02Z', 28) THEN
        RAISE EXCEPTION 'a new sequence number must be stored';
    END IF;
    IF NOT pg_temp.put(2, 1, '2026-12-03T10:00:03Z', 29) THEN
        RAISE EXCEPTION 'the same sequence in a new boot must be stored';
    END IF;

    IF (SELECT count(*) FROM telemetry_samples) <> 3 THEN
        RAISE EXCEPTION 'expected 3 stored rows, got %', (SELECT count(*) FROM telemetry_samples);
    END IF;
    IF (SELECT temperature_c FROM telemetry_samples WHERE boot = 1 AND seq = 1) <> 27.5 THEN
        RAISE EXCEPTION 'the duplicate must not have overwritten the stored value';
    END IF;
    IF (SELECT faulted_metrics FROM telemetry_samples WHERE boot = 1 AND seq = 1) <> '{}'::text[] THEN
        RAISE EXCEPTION 'faulted_metrics must default to an empty array';
    END IF;

    IF NOT pg_temp.put(1, 7, '2026-12-03T10:00:07Z', NULL, ARRAY['soil_moisture_pct']) THEN
        RAISE EXCEPTION 'a sample that only reports a sensor fault must be stored';
    END IF;
END;
$$;

SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(1, 3, '2026-12-03T10:00:09Z', 500)$q$,
    'temperature out of range');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(1, 4, '2026-12-03T10:00:09Z', 'NaN'::double precision)$q$,
    'NaN temperature');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(1, 5, '2026-12-03T10:00:09Z', 20, ARRAY['temperature_c'])$q$,
    'a metric with both a value and a fault');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(1, 6, '2026-12-03T10:00:09Z', 20, ARRAY['wind_kmh'])$q$,
    'a fault for an unknown metric');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(1, 8, '2026-12-03T10:00:09Z', NULL)$q$,
    'a sample without values or faults');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(1, -1, '2026-12-03T10:00:09Z', 20)$q$,
    'negative sequence number');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(4294967296, 9, '2026-12-03T10:00:09Z', 20)$q$,
    'boot counter above 32 bits');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.put(1, 10, '2027-01-01T00:00:00Z', 20)$q$,
    'received on a day without a partition');
SELECT pg_temp.expect_fail(
    $q$SELECT insert_telemetry_sample(
        'ESP32-S3-202611-15-UNKNOWNNNNNN', 1, 1,
        '2026-12-03T10:00:00Z'::timestamptz, '2026-12-03T10:00:01Z'::timestamptz,
        true, 0, false,
        20::double precision, NULL::double precision, NULL::double precision,
        NULL::double precision, NULL::double precision, NULL::double precision,
        NULL::double precision, '{}'::text[])$q$,
    'sample from an unregistered device');

-- ---------------------------------------------------------------- retention

DO $$
BEGIN
    IF NOT pg_temp.put(1, 100, '2026-12-01T05:00:00Z', 20) THEN
        RAISE EXCEPTION 'an old sample must be stored while its partition exists';
    END IF;
    IF (SELECT count(*) FROM telemetry_samples WHERE seq = 100) <> 1 THEN
        RAISE EXCEPTION 'the old sample should be present before the purge';
    END IF;

    IF drop_telemetry_partitions_before(date '2026-12-03') <> 2 THEN
        RAISE EXCEPTION 'expected the partitions of 2026-12-01 and 2026-12-02 to be dropped';
    END IF;

    IF (SELECT count(*) FROM telemetry_samples WHERE seq = 100) <> 0 THEN
        RAISE EXCEPTION 'the old sample must be gone after its partition was dropped';
    END IF;
    IF (SELECT count(*) FROM telemetry_samples WHERE seq IN (1, 2)) <> 3 THEN
        RAISE EXCEPTION 'samples inside the retention window must be kept';
    END IF;
    IF (SELECT count(*) FROM pg_inherits WHERE inhparent = 'public.telemetry_samples'::regclass) <> 5 THEN
        RAISE EXCEPTION 'expected 5 partitions to remain';
    END IF;
    IF drop_telemetry_partitions_before(date '2026-12-03') <> 0 THEN
        RAISE EXCEPTION 'dropping again must do nothing';
    END IF;
END;
$$;

-- --------------------------------------------------------------- aggregates

-- IST hour 15:00 to 16:00 on 2026-12-03, and the IST day of 2026-12-03.
SELECT pg_temp.agg('hour', '2026-12-03T09:30:00Z', '2026-12-03T10:30:00Z', 4, 4, 1);
SELECT pg_temp.agg('hour', '2026-12-03T10:30:00Z', '2026-12-03T11:30:00Z', 4, 4, 1);
SELECT pg_temp.agg('day', '2026-12-02T18:30:00Z', '2026-12-03T18:30:00Z', 8, 96, 0.08);

SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('hour', '2026-12-03T10:00:00Z', '2026-12-03T11:00:00Z', 4, 4, 1)$q$,
    'hour window aligned to the UTC hour instead of the IST hour');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('hour', '2026-12-03T11:30:00Z', '2026-12-03T12:00:00Z', 4, 4, 1)$q$,
    'hour window that is only 30 minutes long');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('day', '2026-12-03T00:00:00Z', '2026-12-04T00:00:00Z', 4, 96, 0.04)$q$,
    'day window aligned to UTC midnight');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('day', '2026-12-03T18:30:00Z', '2026-12-04T17:30:00Z', 4, 96, 0.04)$q$,
    'day window that is 23 hours long');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('week', '2026-12-03T09:30:00Z', '2026-12-03T10:30:00Z', 4, 4, 1)$q$,
    'unknown granularity');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('hour', '2026-12-04T09:30:00Z', '2026-12-04T10:30:00Z', 4, 4, 1.5)$q$,
    'completeness above 1');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('hour', '2026-12-04T09:30:00Z', '2026-12-04T10:30:00Z', -1, 4, 0)$q$,
    'negative sample count');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('hour', '2026-12-04T09:30:00Z', '2026-12-04T10:30:00Z', 0, 0, 0)$q$,
    'zero expected count');
SELECT pg_temp.expect_fail(
    $q$SELECT pg_temp.agg('hour', '2026-12-03T09:30:00Z', '2026-12-03T10:30:00Z', 4, 4, 1)$q$,
    'duplicate aggregate window');
SELECT pg_temp.expect_fail(
    $q$INSERT INTO telemetry_aggregates (
           device_id, granularity, window_start, window_end,
           sample_count, expected_count, completeness, partial, simulated)
       VALUES ('ESP32-S3-202611-15-UNKNOWNNNNNN', 'hour', '2026-12-04T09:30:00Z', '2026-12-04T10:30:00Z', 4, 4, 1, false, false)$q$,
    'aggregate of an unregistered device');
SELECT pg_temp.expect_fail(
    $q$INSERT INTO telemetry_aggregates (
           device_id, granularity, window_start, window_end,
           sample_count, expected_count, completeness, partial, simulated, metrics)
       VALUES ('ESP32-S3-202611-15-TELEMETRY001', 'hour', '2026-12-04T09:30:00Z', '2026-12-04T10:30:00Z', 4, 4, 1, false, false, '[]'::jsonb)$q$,
    'metrics that are not a JSON object');
SELECT pg_temp.expect_fail(
    $q$INSERT INTO telemetry_aggregates (
           device_id, granularity, window_start, window_end,
           sample_count, expected_count, completeness, partial, simulated, rain_total_mm)
       VALUES ('ESP32-S3-202611-15-TELEMETRY001', 'hour', '2026-12-04T09:30:00Z', '2026-12-04T10:30:00Z', 4, 4, 1, false, false, -1)$q$,
    'negative rain total');

ROLLBACK;

SELECT 'telemetry schema tests passed' AS result;
