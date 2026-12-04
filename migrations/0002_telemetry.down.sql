-- 0002_telemetry (down)

BEGIN;

DROP TABLE IF EXISTS telemetry_aggregates;

DROP FUNCTION IF EXISTS drop_telemetry_partitions_before(date);

DROP FUNCTION IF EXISTS ensure_telemetry_partitions(date, integer);

DROP FUNCTION IF EXISTS insert_telemetry_sample(
    text, bigint, bigint, timestamptz, timestamptz, boolean, bigint, boolean,
    double precision, double precision, double precision, double precision,
    double precision, double precision, double precision, text[]
);

DROP TABLE IF EXISTS telemetry_samples;

COMMIT;
