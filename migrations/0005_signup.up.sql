-- 0005_signup (up)
-- Invite-based sign-up of station admins. Only hashes of invite codes are
-- stored. No e-mail address or name is stored here: those live in the identity
-- provider, and requests refer to the user by the opaque subject.

BEGIN;

CREATE TABLE signup_invites (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    code_sha256 bytea NOT NULL,
    station_id  uuid NOT NULL REFERENCES stations (id),
    created_by  text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    redeemed_at timestamptz,
    revoked_at  timestamptz,
    CONSTRAINT signup_invites_hash_len CHECK (octet_length(code_sha256) = 32),
    CONSTRAINT signup_invites_created_by_valid CHECK (char_length(created_by) BETWEEN 1 AND 255),
    CONSTRAINT signup_invites_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT signup_invites_one_end CHECK (redeemed_at IS NULL OR revoked_at IS NULL)
);

CREATE UNIQUE INDEX signup_invites_code_unique ON signup_invites (code_sha256);

COMMENT ON TABLE signup_invites IS 'One-time invites for station admins. The code itself is never stored, only its SHA-256.';

CREATE TABLE signup_requests (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    invite_id  uuid NOT NULL REFERENCES signup_invites (id),
    subject    text NOT NULL,
    station_id uuid NOT NULL REFERENCES stations (id),
    status     text NOT NULL DEFAULT 'pending',
    created_at timestamptz NOT NULL DEFAULT now(),
    decided_at timestamptz,
    decided_by text,
    CONSTRAINT signup_requests_status_valid CHECK (status IN ('pending', 'approved', 'rejected')),
    CONSTRAINT signup_requests_subject_valid CHECK (char_length(subject) BETWEEN 1 AND 255),
    CONSTRAINT signup_requests_decision_consistent CHECK (
        (status = 'pending' AND decided_at IS NULL AND decided_by IS NULL)
        OR (status <> 'pending' AND decided_at IS NOT NULL AND decided_by IS NOT NULL)
    )
);

CREATE UNIQUE INDEX signup_requests_invite_unique ON signup_requests (invite_id);

CREATE UNIQUE INDEX signup_requests_subject_unique ON signup_requests (subject);

CREATE INDEX signup_requests_pending_idx ON signup_requests (created_at) WHERE status = 'pending';

COMMENT ON TABLE signup_requests IS 'Station-admin sign-ups waiting for, or having received, a decision. The user is identified by the identity provider subject only.';

COMMIT;
