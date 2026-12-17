-- 0011_audit (up)
-- An append-only record of who did what. There are no foreign keys: the record
-- must outlive whatever it is about. Only the retention job may delete rows.

BEGIN;

CREATE TABLE audit_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL,
    source      text NOT NULL,
    action      text NOT NULL,
    actor       text,
    station_id  uuid,
    subject     text,
    device_id   text,
    target      text,
    details     jsonb NOT NULL DEFAULT '{}'::jsonb,
    CONSTRAINT audit_events_source_valid CHECK (source ~ '^[a-z][a-z0-9_-]{0,31}$'),
    CONSTRAINT audit_events_action_valid CHECK (action ~ '^[a-z][a-z0-9_]{0,63}$'),
    CONSTRAINT audit_events_actor_valid CHECK (actor IS NULL OR char_length(actor) BETWEEN 1 AND 255),
    CONSTRAINT audit_events_subject_valid CHECK (subject IS NULL OR char_length(subject) BETWEEN 1 AND 255),
    CONSTRAINT audit_events_device_valid CHECK (device_id IS NULL OR char_length(device_id) BETWEEN 1 AND 64),
    CONSTRAINT audit_events_target_valid CHECK (target IS NULL OR char_length(target) BETWEEN 1 AND 200),
    CONSTRAINT audit_events_details_valid CHECK (jsonb_typeof(details) = 'object' AND octet_length(details::text) <= 4096)
);

CREATE INDEX audit_events_station_idx ON audit_events (station_id, id DESC) WHERE station_id IS NOT NULL;

CREATE INDEX audit_events_actor_idx ON audit_events (actor, id DESC) WHERE actor IS NOT NULL;

CREATE INDEX audit_events_action_idx ON audit_events (action, id DESC);

CREATE INDEX audit_events_time_idx ON audit_events (occurred_at);

CREATE FUNCTION audit_events_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' OR TG_OP = 'TRUNCATE' THEN
        RAISE EXCEPTION 'audit events cannot be changed or truncated'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    IF coalesce(current_setting('tgs.audit_purge', true), '') <> 'on' THEN
        RAISE EXCEPTION 'audit events can only be deleted by the retention job'
            USING ERRCODE = 'integrity_constraint_violation';
    END IF;
    RETURN OLD;
END;
$$;

CREATE TRIGGER audit_events_guard
    BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_guard();

CREATE TRIGGER audit_events_no_truncate
    BEFORE TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION audit_events_guard();

COMMENT ON TABLE audit_events IS 'Append-only record of who did what. Only the retention job deletes (it sets tgs.audit_purge for its transaction).';

COMMIT;
