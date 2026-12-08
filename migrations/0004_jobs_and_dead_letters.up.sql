-- 0004_jobs_and_dead_letters (up)
-- Dead letters (messages that could not be accepted) and the small state table
-- of the background jobs.

BEGIN;

CREATE TABLE dead_letters (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at  timestamptz NOT NULL DEFAULT now(),
    topic       text NOT NULL,
    payload     bytea NOT NULL,
    code        text NOT NULL,
    reason      text NOT NULL,
    replayed_at timestamptz,
    CONSTRAINT dead_letters_topic_len CHECK (octet_length(topic) <= 512),
    CONSTRAINT dead_letters_payload_len CHECK (octet_length(payload) <= 8192),
    CONSTRAINT dead_letters_code_len CHECK (octet_length(code) BETWEEN 1 AND 100),
    CONSTRAINT dead_letters_reason_len CHECK (octet_length(reason) <= 500)
);

CREATE INDEX dead_letters_created_idx ON dead_letters (created_at);

CREATE INDEX dead_letters_pending_idx ON dead_letters (id) WHERE replayed_at IS NULL;

COMMENT ON TABLE dead_letters IS 'Messages the backend could not accept, kept with their payload for inspection and replay.';

CREATE TABLE job_state (
    name       text PRIMARY KEY,
    value      timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT job_state_name_valid CHECK (char_length(name) BETWEEN 1 AND 100)
);

COMMENT ON TABLE job_state IS 'Progress markers of the background jobs (for example how far aggregation has got).';

COMMIT;
