-- Schema tests for migrations/0001_core_identity.up.sql
-- Run: psql -v ON_ERROR_STOP=1 -f test/db/core_schema_test.sql
-- Everything runs inside a transaction that is rolled back at the end.

BEGIN;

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

-- ---------------------------------------------------------------- stations

INSERT INTO stations (id, code, name, village, district, state, created_at) VALUES
    ('018f0000-0000-7000-8000-000000000001', 'TANZILREOTI', 'Reoti', 'Reoti', 'Ballia', 'Uttar Pradesh', '2026-12-01T00:00:00Z'),
    ('018f0000-0000-7000-8000-000000000002', 'TANZILSIKANDARPUR', 'Sikandarpur', 'Sikandarpur', 'Ballia', 'Uttar Pradesh', '2026-12-01T00:00:00Z');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state)
    VALUES ('018f0000-0000-7000-8000-000000000010', 'TANZILREOTI', 'Other', 'Other', 'Mau', 'Uttar Pradesh')
$q$, 'duplicate station code');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state)
    VALUES ('018f0000-0000-7000-8000-000000000011', 'tanzilreoti2', 'Other', 'Other', 'Mau', 'Uttar Pradesh')
$q$, 'lowercase station code');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state)
    VALUES ('018f0000-0000-7000-8000-000000000012', 'ABC', 'Other', 'Other', 'Mau', 'Uttar Pradesh')
$q$, 'station code too short');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state)
    VALUES ('018f0000-0000-7000-8000-000000000013', 'TANZILLONGNAME', repeat('a', 25), 'V', 'Mau', 'Uttar Pradesh')
$q$, 'station name longer than 24 characters');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state)
    VALUES ('018f0000-0000-7000-8000-000000000014', 'TANZILSPACE', ' Padded', 'V', 'Mau', 'Uttar Pradesh')
$q$, 'station name with surrounding space');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state, latitude)
    VALUES ('018f0000-0000-7000-8000-000000000015', 'TANZILLATONLY', 'LatOnly', 'V', 'Mau', 'Uttar Pradesh', 26.1)
$q$, 'latitude without longitude');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state, latitude, longitude)
    VALUES ('018f0000-0000-7000-8000-000000000016', 'TANZILBADLAT', 'BadLat', 'V', 'Mau', 'Uttar Pradesh', 91, 80)
$q$, 'latitude out of range');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state, created_at, closed_at)
    VALUES ('018f0000-0000-7000-8000-000000000017', 'TANZILBACKWARDS', 'Backwards', 'V', 'Mau', 'Uttar Pradesh',
            '2026-12-01T00:00:00Z', '2026-11-01T00:00:00Z')
$q$, 'closed before created');

SELECT pg_temp.expect_fail($q$
    INSERT INTO stations (id, code, name, village, district, state)
    VALUES ('018f0000-0000-7000-8000-000000000018', 'TANZILDUPNAME', 'REOTI', 'V', 'Ballia', 'Uttar Pradesh')
$q$, 'same station name in the same district (case-insensitive)');

-- The same name in another district is fine.
INSERT INTO stations (id, code, name, village, district, state)
VALUES ('018f0000-0000-7000-8000-000000000019', 'TANZILREOTIMAU', 'Reoti', 'Reoti', 'Mau', 'Uttar Pradesh');

-- Closing a station frees its name.
UPDATE stations SET closed_at = '2026-12-02T00:00:00Z' WHERE code = 'TANZILSIKANDARPUR';
INSERT INTO stations (id, code, name, village, district, state)
VALUES ('018f0000-0000-7000-8000-00000000001a', 'TANZILSIKANDARPUR2', 'Sikandarpur', 'Sikandarpur', 'Ballia', 'Uttar Pradesh');

-- ----------------------------------------------------------------- devices

INSERT INTO devices (device_id) VALUES
    ('ESP32-S3-202611-15-AAAAAAAAAAAA'),
    ('ESP32-S3-202611-15-BBBBBBBBBBBB'),
    ('ESP32-S3-202611-15-CCCCCCCCCCCC');

INSERT INTO devices (device_id, simulated) VALUES ('SIM-00000001', true);

DO $$
BEGIN
    IF (SELECT simulated FROM devices WHERE device_id = 'ESP32-S3-202611-15-AAAAAAAAAAAA') THEN
        RAISE EXCEPTION 'simulated must default to false';
    END IF;
END;
$$;

SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES ('esp32-s3-202611-15-dddddddddddd')$q$, 'lowercase device id');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES ('ABC1234')$q$, 'device id too short');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES (repeat('A', 65))$q$, 'device id too long');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES ('ESP32--S3-2026')$q$, 'double hyphen');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES ('-ESP32-S3-2026')$q$, 'leading hyphen');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES ('ESP32-S3-2026-')$q$, 'trailing hyphen');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES ('ESP32 S3 202611')$q$, 'space in device id');
SELECT pg_temp.expect_fail($q$INSERT INTO devices (device_id) VALUES ('ESP32-S3-202611-15-AAAAAAAAAAAA')$q$, 'duplicate device id');

-- ---------------------------------------------------------------- bindings

INSERT INTO station_device_bindings (station_id, device_id, valid_from, valid_to) VALUES
    ('018f0000-0000-7000-8000-000000000001', 'ESP32-S3-202611-15-AAAAAAAAAAAA', '2026-01-01T00:00:00Z', '2026-06-01T00:00:00Z'),
    ('018f0000-0000-7000-8000-000000000001', 'ESP32-S3-202611-15-BBBBBBBBBBBB', '2026-06-01T00:00:00Z', NULL);

SELECT pg_temp.expect_fail($q$
    INSERT INTO station_device_bindings (station_id, device_id, valid_from, valid_to)
    VALUES ('018f0000-0000-7000-8000-000000000001', 'ESP32-S3-202611-15-CCCCCCCCCCCC', '2026-03-01T00:00:00Z', '2026-04-01T00:00:00Z')
$q$, 'two devices on one station at the same time');

SELECT pg_temp.expect_fail($q$
    INSERT INTO station_device_bindings (station_id, device_id, valid_from, valid_to)
    VALUES ('018f0000-0000-7000-8000-000000000002', 'ESP32-S3-202611-15-AAAAAAAAAAAA', '2026-05-01T00:00:00Z', NULL)
$q$, 'one device on two stations at the same time');

SELECT pg_temp.expect_fail($q$
    INSERT INTO station_device_bindings (station_id, device_id, valid_from, valid_to)
    VALUES ('018f0000-0000-7000-8000-000000000002', 'ESP32-S3-202611-15-CCCCCCCCCCCC', '2026-02-01T00:00:00Z', '2026-02-01T00:00:00Z')
$q$, 'empty validity range');

SELECT pg_temp.expect_fail($q$
    INSERT INTO station_device_bindings (station_id, device_id, valid_from)
    VALUES ('018f0000-0000-7000-8000-000000000002', 'NOSUCHDEVICE01', '2026-02-01T00:00:00Z')
$q$, 'binding to an unknown device');

SELECT pg_temp.expect_fail($q$
    INSERT INTO station_device_bindings (station_id, device_id, valid_from)
    VALUES ('018f0000-0000-7000-8000-0000000000ff', 'ESP32-S3-202611-15-CCCCCCCCCCCC', '2026-02-01T00:00:00Z')
$q$, 'binding to an unknown station');

-- Back-to-back bindings of the same device on another station are allowed.
INSERT INTO station_device_bindings (station_id, device_id, valid_from, valid_to)
VALUES ('018f0000-0000-7000-8000-000000000002', 'ESP32-S3-202611-15-AAAAAAAAAAAA', '2026-06-01T00:00:00Z', NULL);

-- ----------------------------------------------------------- role_assignments

INSERT INTO role_assignments (subject, role, station_id) VALUES
    ('sub-admin', 'platform_admin', NULL),
    ('sub-dev', 'developer', NULL),
    ('sub-sa', 'station_admin', '018f0000-0000-7000-8000-000000000001'),
    ('sub-farmer', 'farmer', '018f0000-0000-7000-8000-000000000001'),
    ('sub-farmer', 'farmer', '018f0000-0000-7000-8000-000000000002');

SELECT pg_temp.expect_fail($q$INSERT INTO role_assignments (subject, role) VALUES ('x', 'farmer')$q$, 'farmer without station');
SELECT pg_temp.expect_fail($q$INSERT INTO role_assignments (subject, role) VALUES ('x', 'station_admin')$q$, 'station admin without station');
SELECT pg_temp.expect_fail($q$
    INSERT INTO role_assignments (subject, role, station_id)
    VALUES ('x', 'platform_admin', '018f0000-0000-7000-8000-000000000001')
$q$, 'platform admin with a station');
SELECT pg_temp.expect_fail($q$
    INSERT INTO role_assignments (subject, role, station_id)
    VALUES ('x', 'developer', '018f0000-0000-7000-8000-000000000001')
$q$, 'developer with a station');
SELECT pg_temp.expect_fail($q$INSERT INTO role_assignments (subject, role) VALUES ('x', 'root')$q$, 'unknown role');
SELECT pg_temp.expect_fail($q$INSERT INTO role_assignments (subject, role) VALUES ('', 'platform_admin')$q$, 'empty subject');
SELECT pg_temp.expect_fail($q$
    INSERT INTO role_assignments (subject, role, station_id)
    VALUES ('sub-farmer', 'farmer', '018f0000-0000-7000-8000-000000000001')
$q$, 'duplicate active station assignment');
SELECT pg_temp.expect_fail($q$INSERT INTO role_assignments (subject, role) VALUES ('sub-admin', 'platform_admin')$q$, 'duplicate active global assignment');
SELECT pg_temp.expect_fail($q$
    INSERT INTO role_assignments (subject, role, station_id)
    VALUES ('x', 'farmer', '018f0000-0000-7000-8000-0000000000ff')
$q$, 'assignment to an unknown station');

-- A revoked assignment can be granted again.
UPDATE role_assignments SET revoked_at = now()
WHERE subject = 'sub-farmer' AND station_id = '018f0000-0000-7000-8000-000000000001';
INSERT INTO role_assignments (subject, role, station_id)
VALUES ('sub-farmer', 'farmer', '018f0000-0000-7000-8000-000000000001');

-- Another subject may hold the same global role.
INSERT INTO role_assignments (subject, role) VALUES ('sub-admin-2', 'platform_admin');

ROLLBACK;

SELECT 'core schema tests passed' AS result;
