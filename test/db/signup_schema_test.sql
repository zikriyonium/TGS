-- Schema tests for migrations/0005_signup.up.sql
-- Run: psql -v ON_ERROR_STOP=1 -f test/db/signup_schema_test.sql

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
VALUES ('018f0000-0000-7000-8000-0000000000a1', 'TANZILSIGN01', 'Sign One', 'V', 'D', 'S', now() - interval '1 day');

INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at)
VALUES (sha256(convert_to('code-a', 'UTF8')), '018f0000-0000-7000-8000-0000000000a1', 'admin-sub', now() + interval '7 days');

INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at)
VALUES (sha256(convert_to('code-b', 'UTF8')), '018f0000-0000-7000-8000-0000000000a1', 'admin-sub', now() + interval '7 days');

-- ----------------------------------------------------------------- invites

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at)
       VALUES (sha256(convert_to('code-a', 'UTF8')), '018f0000-0000-7000-8000-0000000000a1', 'admin-sub', now() + interval '1 day')$q$,
    'the same code twice');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at)
       VALUES (decode('00', 'hex'), '018f0000-0000-7000-8000-0000000000a1', 'admin-sub', now() + interval '1 day')$q$,
    'hash of the wrong length');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at)
       VALUES (sha256(convert_to('code-c', 'UTF8')), '018f0000-0000-7000-8000-0000000000a1', 'admin-sub', now() - interval '1 day')$q$,
    'an invite that expires before it was created');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at, redeemed_at, revoked_at)
       VALUES (sha256(convert_to('code-d', 'UTF8')), '018f0000-0000-7000-8000-0000000000a1', 'admin-sub', now() + interval '1 day', now(), now())$q$,
    'an invite both redeemed and revoked');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at)
       VALUES (sha256(convert_to('code-e', 'UTF8')), '018f0000-0000-7000-8000-0000000000ff', 'admin-sub', now() + interval '1 day')$q$,
    'an invite for an unknown station');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_invites (code_sha256, station_id, created_by, expires_at)
       VALUES (sha256(convert_to('code-f', 'UTF8')), '018f0000-0000-7000-8000-0000000000a1', '', now() + interval '1 day')$q$,
    'an invite without a creator');

-- ---------------------------------------------------------------- requests

INSERT INTO signup_requests (invite_id, subject, station_id)
SELECT id, 'kc-user-1', station_id FROM signup_invites WHERE code_sha256 = sha256(convert_to('code-a', 'UTF8'));

DO $$
BEGIN
    IF (SELECT status FROM signup_requests WHERE subject = 'kc-user-1') <> 'pending' THEN
        RAISE EXCEPTION 'a new request must be pending';
    END IF;
END;
$$;

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_requests (invite_id, subject, station_id)
       SELECT id, 'kc-user-2', station_id FROM signup_invites WHERE code_sha256 = sha256(convert_to('code-a', 'UTF8'))$q$,
    'two requests for one invite');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_requests (invite_id, subject, station_id)
       SELECT id, 'kc-user-1', station_id FROM signup_invites WHERE code_sha256 = sha256(convert_to('code-b', 'UTF8'))$q$,
    'two requests for one user');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_requests (invite_id, subject, station_id, status)
       SELECT id, 'kc-user-3', station_id, 'maybe' FROM signup_invites WHERE code_sha256 = sha256(convert_to('code-b', 'UTF8'))$q$,
    'unknown status');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_requests (invite_id, subject, station_id, status)
       SELECT id, 'kc-user-3', station_id, 'approved' FROM signup_invites WHERE code_sha256 = sha256(convert_to('code-b', 'UTF8'))$q$,
    'a decided request without decision data');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_requests (invite_id, subject, station_id, decided_at, decided_by)
       SELECT id, 'kc-user-3', station_id, now(), 'admin-sub' FROM signup_invites WHERE code_sha256 = sha256(convert_to('code-b', 'UTF8'))$q$,
    'a pending request with decision data');

SELECT pg_temp.expect_fail(
    $q$UPDATE signup_requests SET status = 'approved' WHERE subject = 'kc-user-1'$q$,
    'approving without recording who decided');

SELECT pg_temp.expect_fail(
    $q$INSERT INTO signup_requests (invite_id, subject, station_id)
       VALUES ('00000000-0000-0000-0000-000000000000', 'kc-user-4', '018f0000-0000-7000-8000-0000000000a1')$q$,
    'a request for an unknown invite');

UPDATE signup_requests SET status = 'approved', decided_at = now(), decided_by = 'admin-sub' WHERE subject = 'kc-user-1';

ROLLBACK;

SELECT 'signup schema tests passed' AS result;
