-- 0009_farmer_access (down)

BEGIN;

DROP INDEX IF EXISTS role_assignments_station_farmers_idx;
ALTER TABLE role_assignments DROP CONSTRAINT IF EXISTS role_assignments_revoked_by_valid;
ALTER TABLE role_assignments DROP COLUMN IF EXISTS revoked_by;

COMMIT;
