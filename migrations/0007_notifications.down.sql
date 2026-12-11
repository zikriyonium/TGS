-- 0007_notifications (down)

BEGIN;

DROP TABLE IF EXISTS notifications;

DROP INDEX IF EXISTS alert_events_unprocessed_idx;
ALTER TABLE alert_events DROP COLUMN IF EXISTS fanned_out_at;
ALTER TABLE alert_events ADD COLUMN delivered_at timestamptz;
CREATE INDEX alert_events_pending_idx ON alert_events (id) WHERE delivered_at IS NULL AND NOT simulated;

COMMIT;
