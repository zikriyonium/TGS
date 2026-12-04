-- 0002_telemetry (up)
-- Raw telemetry in daily range partitions by received_at (ADR-001, D-001) and
-- hourly/daily aggregates. Partitions are created ahead of time with
-- ensure_telemetry_partitions() and dropped with
-- drop_telemetry_partitions_before(). There is no default partition: a row
-- whose day has no partition is rejected, so the failure is loud and the
-- sender retries.

BEGIN;

CREATE TABLE telemetry_samples (
    device_id           text NOT NULL REFERENCES devices (device_id),
    boot                bigint NOT NULL,
    seq                 bigint NOT NULL,
    device_time         timestamptz NOT NULL,
    received_at         timestamptz NOT NULL,
    clock_synced        boolean NOT NULL,
    calibration_version bigint NOT NULL,
    simulated           boolean NOT NULL,
    temperature_c       double precision,
    humidity_pct        double precision,
    pressure_hpa        double precision,
    dew_point_c         double precision,
    soil_moisture_pct   double precision,
    rain_mm             double precision,
    battery_v           double precision,
    faulted_metrics     text[] NOT NULL DEFAULT '{}',
    CONSTRAINT telemetry_boot_range CHECK (boot BETWEEN 0 AND 4294967295),
    CONSTRAINT telemetry_seq_range CHECK (seq >= 0),
    CONSTRAINT telemetry_calibration_range CHECK (calibration_version BETWEEN 0 AND 4294967295),
    CONSTRAINT telemetry_temperature_range CHECK (temperature_c IS NULL OR temperature_c BETWEEN -40 AND 85),
    CONSTRAINT telemetry_humidity_range CHECK (humidity_pct IS NULL OR humidity_pct BETWEEN 0 AND 100),
    CONSTRAINT telemetry_pressure_range CHECK (pressure_hpa IS NULL OR pressure_hpa BETWEEN 300 AND 1100),
    CONSTRAINT telemetry_dew_point_range CHECK (dew_point_c IS NULL OR dew_point_c BETWEEN -80 AND 85),
    CONSTRAINT telemetry_soil_range CHECK (soil_moisture_pct IS NULL OR soil_moisture_pct BETWEEN 0 AND 100),
    CONSTRAINT telemetry_rain_range CHECK (rain_mm IS NULL OR rain_mm BETWEEN 0 AND 500),
    CONSTRAINT telemetry_battery_range CHECK (battery_v IS NULL OR battery_v BETWEEN 0 AND 30),
    CONSTRAINT telemetry_faulted_known CHECK (
        faulted_metrics <@ ARRAY[
            'temperature_c', 'humidity_pct', 'pressure_hpa', 'dew_point_c',
            'soil_moisture_pct', 'rain_mm', 'battery_v'
        ]::text[]
    ),
    CONSTRAINT telemetry_fault_value_exclusive CHECK (
        (temperature_c IS NULL OR NOT ('temperature_c' = ANY (faulted_metrics)))
        AND (humidity_pct IS NULL OR NOT ('humidity_pct' = ANY (faulted_metrics)))
        AND (pressure_hpa IS NULL OR NOT ('pressure_hpa' = ANY (faulted_metrics)))
        AND (dew_point_c IS NULL OR NOT ('dew_point_c' = ANY (faulted_metrics)))
        AND (soil_moisture_pct IS NULL OR NOT ('soil_moisture_pct' = ANY (faulted_metrics)))
        AND (rain_mm IS NULL OR NOT ('rain_mm' = ANY (faulted_metrics)))
        AND (battery_v IS NULL OR NOT ('battery_v' = ANY (faulted_metrics)))
    ),
    CONSTRAINT telemetry_not_empty CHECK (
        num_nonnulls(temperature_c, humidity_pct, pressure_hpa, dew_point_c,
                     soil_moisture_pct, rain_mm, battery_v) + cardinality(faulted_metrics) > 0
    )
) PARTITION BY RANGE (received_at);

CREATE INDEX telemetry_samples_key_idx
    ON telemetry_samples (device_id, boot, seq);

CREATE INDEX telemetry_samples_time_idx
    ON telemetry_samples (device_id, device_time)
    WHERE clock_synced;

COMMENT ON TABLE telemetry_samples IS 'Raw telemetry, kept for the configured raw window only. Ordering is by (boot, seq), never by device_time.';

-- Inserts a sample exactly once. A per-device advisory lock serialises
-- concurrent deliveries of the same device so the existence check below cannot
-- race. Returns true when the row was stored and false for a duplicate
-- (same device, boot and seq), including a redelivery on another day.
CREATE FUNCTION insert_telemetry_sample(
    p_device_id text,
    p_boot bigint,
    p_seq bigint,
    p_device_time timestamptz,
    p_received_at timestamptz,
    p_clock_synced boolean,
    p_calibration_version bigint,
    p_simulated boolean,
    p_temperature_c double precision,
    p_humidity_pct double precision,
    p_pressure_hpa double precision,
    p_dew_point_c double precision,
    p_soil_moisture_pct double precision,
    p_rain_mm double precision,
    p_battery_v double precision,
    p_faulted_metrics text[]
) RETURNS boolean
LANGUAGE plpgsql
AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended(p_device_id, 0));

    IF EXISTS (
        SELECT 1
        FROM telemetry_samples
        WHERE device_id = p_device_id AND boot = p_boot AND seq = p_seq
    ) THEN
        RETURN false;
    END IF;

    INSERT INTO telemetry_samples (
        device_id, boot, seq, device_time, received_at, clock_synced,
        calibration_version, simulated,
        temperature_c, humidity_pct, pressure_hpa, dew_point_c,
        soil_moisture_pct, rain_mm, battery_v, faulted_metrics
    ) VALUES (
        p_device_id, p_boot, p_seq, p_device_time, p_received_at, p_clock_synced,
        p_calibration_version, p_simulated,
        p_temperature_c, p_humidity_pct, p_pressure_hpa, p_dew_point_c,
        p_soil_moisture_pct, p_rain_mm, p_battery_v, COALESCE(p_faulted_metrics, '{}')
    );
    RETURN true;
END;
$$;

-- Creates one daily partition (UTC day) for each of p_days days starting at
-- p_from. Returns how many were created; existing partitions are left alone.
CREATE FUNCTION ensure_telemetry_partitions(p_from date, p_days integer)
RETURNS integer
LANGUAGE plpgsql
AS $$
DECLARE
    d date;
    part_name text;
    created integer := 0;
BEGIN
    IF p_days < 1 OR p_days > 366 THEN
        RAISE EXCEPTION 'p_days must be between 1 and 366' USING ERRCODE = 'check_violation';
    END IF;

    FOR i IN 0 .. p_days - 1 LOOP
        d := p_from + i;
        part_name := 'telemetry_samples_' || to_char(d, 'YYYYMMDD');
        IF to_regclass(format('public.%I', part_name)) IS NULL THEN
            EXECUTE format(
                'CREATE TABLE public.%I PARTITION OF public.telemetry_samples FOR VALUES FROM (%L) TO (%L)',
                part_name,
                (d::timestamp AT TIME ZONE 'UTC'),
                ((d + 1)::timestamp AT TIME ZONE 'UTC')
            );
            created := created + 1;
        END IF;
    END LOOP;
    RETURN created;
END;
$$;

-- Drops every daily partition whose day is before p_cutoff. Returns how many
-- were dropped. Only partitions named telemetry_samples_YYYYMMDD are touched.
CREATE FUNCTION drop_telemetry_partitions_before(p_cutoff date)
RETURNS integer
LANGUAGE plpgsql
AS $$
DECLARE
    part record;
    dropped integer := 0;
BEGIN
    FOR part IN
        SELECT c.relname
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        WHERE i.inhparent = 'public.telemetry_samples'::regclass
          AND c.relname ~ '^telemetry_samples_[0-9]{8}$'
        ORDER BY c.relname
    LOOP
        IF to_date(substr(part.relname, 19), 'YYYYMMDD') < p_cutoff THEN
            EXECUTE format('DROP TABLE public.%I', part.relname);
            dropped := dropped + 1;
        END IF;
    END LOOP;
    RETURN dropped;
END;
$$;

-- Hourly and daily aggregates. Windows are aligned to IST (D-012). Hours start
-- at minute 30 of the UTC hour. interval '24 hours' is used instead of
-- '1 day' so the check does not depend on the session time zone.
CREATE TABLE telemetry_aggregates (
    device_id            text NOT NULL REFERENCES devices (device_id),
    granularity          text NOT NULL,
    window_start         timestamptz NOT NULL,
    window_end           timestamptz NOT NULL,
    sample_count         integer NOT NULL,
    expected_count       integer NOT NULL,
    completeness         double precision NOT NULL,
    partial              boolean NOT NULL,
    unsynced_samples     integer NOT NULL DEFAULT 0,
    rejected_samples     integer NOT NULL DEFAULT 0,
    simulated            boolean NOT NULL,
    calibration_versions bigint[] NOT NULL DEFAULT '{}',
    rain_total_mm        double precision NOT NULL DEFAULT 0,
    metrics              jsonb NOT NULL DEFAULT '{}',
    computed_at          timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (device_id, granularity, window_start),
    CONSTRAINT aggregates_granularity CHECK (granularity IN ('hour', 'day')),
    CONSTRAINT aggregates_hour_window CHECK (
        granularity <> 'hour' OR (
            (window_start AT TIME ZONE 'Asia/Kolkata') = date_trunc('hour', window_start AT TIME ZONE 'Asia/Kolkata')
            AND window_end = window_start + interval '1 hour'
        )
    ),
    CONSTRAINT aggregates_day_window CHECK (
        granularity <> 'day' OR (
            (window_start AT TIME ZONE 'Asia/Kolkata') = date_trunc('day', window_start AT TIME ZONE 'Asia/Kolkata')
            AND window_end = window_start + interval '24 hours'
        )
    ),
    CONSTRAINT aggregates_counts CHECK (
        sample_count >= 0 AND expected_count >= 1 AND unsynced_samples >= 0 AND rejected_samples >= 0
    ),
    CONSTRAINT aggregates_completeness CHECK (completeness >= 0 AND completeness <= 1),
    CONSTRAINT aggregates_rain CHECK (rain_total_mm >= 0),
    CONSTRAINT aggregates_metrics_object CHECK (jsonb_typeof(metrics) = 'object')
);

COMMENT ON TABLE telemetry_aggregates IS 'Hourly and daily aggregates with sample count, completeness and a partial flag (original document, section 8.5).';

COMMIT;
