-- 0001_core_identity (down)
-- Drops the tables in dependency order. The btree_gist extension is left in
-- place because other migrations may rely on it.

BEGIN;

DROP TABLE IF EXISTS role_assignments;
DROP TABLE IF EXISTS station_device_bindings;
DROP TABLE IF EXISTS devices;
DROP TABLE IF EXISTS stations;

COMMIT;
DROP EXTENSION IF EXISTS btree_gist;
