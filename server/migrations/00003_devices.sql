-- Plant species thresholds, the device registry, plants and device bindings.

-- +goose Up
-- Four-point bands per metric: below min or above max is critical, between ideal_min and
-- ideal_max is ideal (the simple band model from plantie's EMOJI-MOOD-ALGORITHM.md).
-- The real table is owed by product (PRD section 8, item 4); rows carry their source.
CREATE TABLE plant_species (
    key            text PRIMARY KEY CHECK (key ~ '^[a-z0-9_]{1,40}$'),
    latin_name     text,
    category       text NOT NULL,
    temp_min       float8 NOT NULL,
    temp_ideal_min float8 NOT NULL,
    temp_ideal_max float8 NOT NULL,
    temp_max       float8 NOT NULL,
    rh_min         float8 NOT NULL,
    rh_ideal_min   float8 NOT NULL,
    rh_ideal_max   float8 NOT NULL,
    rh_max         float8 NOT NULL,
    soil_min       float8 NOT NULL,
    soil_ideal_min float8 NOT NULL,
    soil_ideal_max float8 NOT NULL,
    soil_max       float8 NOT NULL,
    source         text NOT NULL,                 -- e.g. 'placeholder_v0' until product supplies values
    enabled        boolean NOT NULL DEFAULT true,
    sort_order     int NOT NULL DEFAULT 0,
    updated_at     timestamptz(0) NOT NULL,
    CHECK (temp_min < temp_ideal_min AND temp_ideal_min < temp_ideal_max AND temp_ideal_max < temp_max),
    CHECK (0 <= rh_min AND rh_min < rh_ideal_min AND rh_ideal_min < rh_ideal_max AND rh_ideal_max < rh_max AND rh_max <= 100),
    CHECK (0 <= soil_min AND soil_min < soil_ideal_min AND soil_ideal_min < soil_ideal_max AND soil_ideal_max < soil_max AND soil_max <= 100)
);

-- The profile every new plant starts with. `server seed` refreshes it together with the others.
INSERT INTO plant_species (key, category, temp_min, temp_ideal_min, temp_ideal_max, temp_max,
                           rh_min, rh_ideal_min, rh_ideal_max, rh_max,
                           soil_min, soil_ideal_min, soil_ideal_max, soil_max, source, sort_order, updated_at)
VALUES ('generic', 'generic', 10, 18, 28, 35, 25, 40, 70, 90, 15, 30, 60, 85, 'placeholder_v0', 0, '2026-11-19T00:00:00Z');

-- Registry of manufactured monitors. Rows come from provisioning (later: an admin import)
-- or, for testing, from the developer tools.
CREATE TABLE devices (
    id                    uuid PRIMARY KEY,
    serial                text NOT NULL UNIQUE CHECK (serial ~ '^[A-Za-z0-9_-]{4,64}$'),
    model                 text NOT NULL,
    ble_name              text,
    -- Two different secrets, stored as sha256: the claim code proves possession when binding;
    -- the ingest key authenticates direct uploads. A past owner who knows the claim code
    -- must not be able to forge readings, so they are never the same value.
    claim_hash            bytea,
    ingest_key_hash       bytea,
    firmware_version      text,
    battery_pct           smallint CHECK (battery_pct BETWEEN 0 AND 100),
    rssi_dbm              smallint CHECK (rssi_dbm BETWEEN -127 AND 20),
    reported_interval_min smallint CHECK (reported_interval_min > 0),
    last_seen_at          timestamptz(0),            -- last time new readings arrived
    is_virtual            boolean NOT NULL DEFAULT false,
    created_at            timestamptz(0) NOT NULL,
    updated_at            timestamptz(0) NOT NULL
);

-- A plant owns its readings and diagnoses. It is created when a device is bound, hidden
-- (archived) when the device is unbound, and deleted when purge_after passes.
CREATE TABLE plants (
    id                        uuid PRIMARY KEY,
    user_id                   uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name                      text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 30),
    location                  text CHECK (location IS NULL OR char_length(location) BETWEEN 1 AND 30),
    species_key               text NOT NULL DEFAULT 'generic' REFERENCES plant_species (key),
    watering_reminder_enabled boolean NOT NULL DEFAULT true,
    watering_reminder_minute  smallint NOT NULL DEFAULT 540 CHECK (watering_reminder_minute BETWEEN 0 AND 1439),
    last_reading_at           timestamptz(0),
    archived_at               timestamptz(0),
    purge_after               timestamptz(0),
    created_at                timestamptz(0) NOT NULL,
    updated_at                timestamptz(0) NOT NULL,
    CHECK ((archived_at IS NULL) = (purge_after IS NULL))
);
CREATE INDEX plants_user_active_idx ON plants (user_id) WHERE archived_at IS NULL;
CREATE INDEX plants_purge_due_idx ON plants (purge_after) WHERE purge_after IS NOT NULL;

-- Ownership history. The name and the wanted report interval belong to the binding, not to
-- the registry row, so they do not survive a change of owner.
CREATE TABLE device_bindings (
    id                  uuid PRIMARY KEY,
    device_id           uuid NOT NULL REFERENCES devices (id),
    user_id             uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    plant_id            uuid NOT NULL REFERENCES plants (id) ON DELETE CASCADE,
    name                text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 20),   -- PRD FR-5
    report_interval_min smallint NOT NULL DEFAULT 10 CHECK (report_interval_min IN (10, 30, 60)),
    bound_at            timestamptz(0) NOT NULL,
    unbound_at          timestamptz(0),
    unbind_reason       text CHECK (unbind_reason IN ('user', 'account_deletion', 'admin'))
);
-- A device is bound to at most one account at a time (PRD FR-1), enforced by the database.
CREATE UNIQUE INDEX device_bindings_active_device_key ON device_bindings (device_id) WHERE unbound_at IS NULL;
CREATE UNIQUE INDEX device_bindings_active_plant_key ON device_bindings (plant_id) WHERE unbound_at IS NULL;
CREATE INDEX device_bindings_user_active_idx ON device_bindings (user_id) WHERE unbound_at IS NULL;
CREATE INDEX device_bindings_device_hist_idx ON device_bindings (device_id, bound_at DESC);

-- +goose Down
DROP TABLE device_bindings;
DROP TABLE plants;
DROP TABLE devices;
DROP TABLE plant_species;
