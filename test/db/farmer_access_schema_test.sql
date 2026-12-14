-- Schema tests for migrations/0009_farmer_access.up.sql
-- Run: psql -v ON_ERROR_STOP=1 -f test/db/farmer_access_schema_test.sql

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
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'role_assignments' AND column_name = 'revoked_by') THEN
        RAISE EXCEPTION 'role_assignments.revoked_by must exist';
    END IF;
END;
$$;

INSERT INTO stations (id, code, name, village, district, state, created_at)
VALUES ('018f0000-0000-7000-8000-0000000000e1', 'TANZILFARM01', 'Farm One', 'V', 'D', 'S', '2026-12-01T00:00:00Z');

INSERT INTO role_assignments (subject, role, station_id, created_by)
VALUES ('farmer-sub-1', 'farmer', '018f0000-0000-7000-8000-0000000000e1', 'admin-sub');

SELECT pg_temp.expect_fail(
    $q$UPDATE role_assignments SET revoked_by = 'admin-sub' WHERE subject = 'farmer-sub-1'$q$,
    'revoked_by without revoked_at');

SELECT pg_temp.expect_fail(
    $q$UPDATE role_assignments SET revoked_at = now(), revoked_by = '' WHERE subject = 'farmer-sub-1'$q$,
    'an empty revoked_by');

SELECT pg_temp.expect_fail(
    $q$UPDATE role_assignments SET revoked_at = now(), revoked_by = repeat('a', 256) WHERE subject = 'farmer-sub-1'$q$,
    'a revoked_by longer than 255');

UPDATE role_assignments SET revoked_at = now(), revoked_by = 'admin-sub' WHERE subject = 'farmer-sub-1';

-- A revoked assignment can be granted again.
INSERT INTO role_assignments (subject, role, station_id, created_by)
VALUES ('farmer-sub-1', 'farmer', '018f0000-0000-7000-8000-0000000000e1', 'admin-sub');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO role_assignments (subject, role, station_id)
       VALUES ('farmer-sub-1', 'farmer', '018f0000-0000-7000-8000-0000000000e1')$q$,
    'a second active assignment of the same farmer');

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'role_assignments_station_farmers_idx') THEN
        RAISE EXCEPTION 'the index of a station''s farmers must exist';
    END IF;
END;
$$;

ROLLBACK;

SELECT 'farmer access schema tests passed' AS result;
