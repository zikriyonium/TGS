-- 0011_audit (down)

BEGIN;

DROP TRIGGER IF EXISTS audit_events_no_truncate ON audit_events;
DROP TRIGGER IF EXISTS audit_events_guard ON audit_events;
DROP FUNCTION IF EXISTS audit_events_guard();
DROP TABLE IF EXISTS audit_events;

COMMIT;
