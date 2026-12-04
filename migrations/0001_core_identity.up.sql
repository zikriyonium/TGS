-- 0001_core_identity (up)
-- Core relational tables: stations, devices, station-device bindings and role
-- assignments. No telemetry tables here; those depend on ADR-001.

BEGIN;

CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE stations (
    id         uuid PRIMARY KEY,
    code       text NOT NULL,
    name       text NOT NULL,
    village    text NOT NULL,
    district   text NOT NULL,
    state      text NOT NULL,
    latitude   double precision,
    longitude  double precision,
    created_at timestamptz NOT NULL DEFAULT now(),
    closed_at  timestamptz,
    CONSTRAINT stations_code_format CHECK (code ~ '^[A-Z0-9]{4,32}$'),
    CONSTRAINT stations_code_unique UNIQUE (code),
    CONSTRAINT stations_name_valid CHECK (char_length(name) BETWEEN 1 AND 24 AND name = btrim(name)),
    CONSTRAINT stations_village_valid CHECK (char_length(village) BETWEEN 1 AND 100 AND village = btrim(village)),
    CONSTRAINT stations_district_valid CHECK (char_length(district) BETWEEN 1 AND 100 AND district = btrim(district)),
    CONSTRAINT stations_state_valid CHECK (char_length(state) BETWEEN 1 AND 100 AND state = btrim(state)),
    CONSTRAINT stations_geo_pair CHECK ((latitude IS NULL) = (longitude IS NULL)),
    CONSTRAINT stations_latitude_range CHECK (latitude IS NULL OR latitude BETWEEN -90 AND 90),
    CONSTRAINT stations_longitude_range CHECK (longitude IS NULL OR longitude BETWEEN -180 AND 180),
    CONSTRAINT stations_closed_after_created CHECK (closed_at IS NULL OR closed_at > created_at)
);

-- A station name is unique within a district while the station is open.
CREATE UNIQUE INDEX stations_open_name_unique
    ON stations (state, district, lower(name))
    WHERE closed_at IS NULL;

COMMENT ON TABLE stations IS 'Logical, long-lived observation points. station_code is immutable.';

CREATE TABLE devices (
    device_id  text PRIMARY KEY,
    simulated  boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    CONSTRAINT devices_id_format CHECK (
        device_id ~ '^[A-Z0-9][A-Z0-9-]{6,62}[A-Z0-9]$' AND device_id !~ '--'
    ),
    CONSTRAINT devices_revoked_after_created CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);

COMMENT ON TABLE devices IS 'Physical boards. device_id is public and is not a credential.';

CREATE TABLE station_device_bindings (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    station_id uuid NOT NULL REFERENCES stations (id),
    device_id  text NOT NULL REFERENCES devices (device_id),
    valid_from timestamptz NOT NULL,
    valid_to   timestamptz,
    CONSTRAINT bindings_range_valid CHECK (valid_to IS NULL OR valid_to > valid_from),
    CONSTRAINT bindings_station_no_overlap EXCLUDE USING gist (
        station_id WITH =,
        tstzrange(valid_from, valid_to, '[)') WITH &&
    ),
    CONSTRAINT bindings_device_no_overlap EXCLUDE USING gist (
        device_id WITH =,
        tstzrange(valid_from, valid_to, '[)') WITH &&
    )
);

COMMENT ON TABLE station_device_bindings IS 'Which device served which station during [valid_from, valid_to). valid_to NULL means still active.';

CREATE TABLE role_assignments (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject    text NOT NULL,
    role       text NOT NULL,
    station_id uuid REFERENCES stations (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    created_by text,
    revoked_at timestamptz,
    CONSTRAINT role_assignments_subject_valid CHECK (char_length(subject) BETWEEN 1 AND 255),
    CONSTRAINT role_assignments_role_valid CHECK (
        role IN ('platform_admin', 'station_admin', 'farmer', 'developer')
    ),
    CONSTRAINT role_assignments_scope_valid CHECK (
        (role IN ('platform_admin', 'developer') AND station_id IS NULL)
        OR (role IN ('station_admin', 'farmer') AND station_id IS NOT NULL)
    )
);

-- At most one active assignment per (subject, role, scope). A NULL station
-- (global scope) is mapped to the nil UUID so that it takes part in the index.
CREATE UNIQUE INDEX role_assignments_active_unique
    ON role_assignments (subject, role, COALESCE(station_id, '00000000-0000-0000-0000-000000000000'::uuid))
    WHERE revoked_at IS NULL;

CREATE INDEX role_assignments_subject_idx
    ON role_assignments (subject)
    WHERE revoked_at IS NULL;

COMMENT ON TABLE role_assignments IS 'Role grants keyed by the identity provider subject (opaque ID). No personal data is stored here.';

COMMIT;
