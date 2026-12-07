-- 0003_push_tokens (up)
-- FCM registration tokens of the apps, one row per (user, device token).
-- Only the user's identity-provider subject is stored, no name or e-mail.

BEGIN;

CREATE TABLE push_tokens (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    subject      text NOT NULL,
    platform     text NOT NULL,
    token        text NOT NULL,
    token_sha256 bytea NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT push_tokens_subject_valid CHECK (char_length(subject) BETWEEN 1 AND 255),
    CONSTRAINT push_tokens_platform_valid CHECK (platform IN ('android')),
    CONSTRAINT push_tokens_token_valid CHECK (char_length(token) BETWEEN 1 AND 4096),
    CONSTRAINT push_tokens_hash_valid CHECK (octet_length(token_sha256) = 32)
);

CREATE UNIQUE INDEX push_tokens_subject_token_unique ON push_tokens (subject, token_sha256);

CREATE INDEX push_tokens_token_idx ON push_tokens (token_sha256);

COMMENT ON TABLE push_tokens IS 'FCM tokens for alert notifications. A token belongs to one user at a time: registering it for another user removes the old row.';

COMMIT;
