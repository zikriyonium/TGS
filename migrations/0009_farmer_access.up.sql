-- 0009_farmer_access (up)
-- Farmers get access to a station from a station admin. Record who took the
-- access away, and make the list of a station's farmers fast.

BEGIN;

ALTER TABLE role_assignments ADD COLUMN revoked_by text;

ALTER TABLE role_assignments ADD CONSTRAINT role_assignments_revoked_by_valid CHECK (
    revoked_by IS NULL OR (revoked_at IS NOT NULL AND char_length(revoked_by) BETWEEN 1 AND 255)
);

CREATE INDEX role_assignments_station_farmers_idx
    ON role_assignments (station_id, id)
    WHERE role = 'farmer' AND revoked_at IS NULL;

COMMIT;
