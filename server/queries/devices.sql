-- Species --------------------------------------------------------------------------------

-- name: UpsertSpecies :exec
INSERT INTO plant_species (key, rank, latin_name, genus, common_name, water_needs, confidence,
                           temp_min, temp_ideal_min, temp_ideal_max, temp_max,
                           vpd_min, vpd_ideal_min, vpd_ideal_max, vpd_max,
                           rh_min, rh_ideal_min, rh_ideal_max, rh_max,
                           soil_min, soil_ideal_min, soil_ideal_max, soil_max,
                           source, enabled, sort_order, updated_at)
VALUES (@key, @rank, sqlc.narg('latin_name'), sqlc.narg('genus'), sqlc.narg('common_name'), @water_needs, sqlc.narg('confidence'),
        @temp_min, @temp_ideal_min, @temp_ideal_max, @temp_max,
        sqlc.narg('vpd_min'), sqlc.narg('vpd_ideal_min'), sqlc.narg('vpd_ideal_max'), sqlc.narg('vpd_max'),
        @rh_min, @rh_ideal_min, @rh_ideal_max, @rh_max,
        @soil_min, @soil_ideal_min, @soil_ideal_max, @soil_max,
        @source, true, @sort_order, @now::timestamptz)
ON CONFLICT (key) DO UPDATE
    SET rank = EXCLUDED.rank, latin_name = EXCLUDED.latin_name, genus = EXCLUDED.genus,
        common_name = EXCLUDED.common_name, water_needs = EXCLUDED.water_needs, confidence = EXCLUDED.confidence,
        temp_min = EXCLUDED.temp_min, temp_ideal_min = EXCLUDED.temp_ideal_min,
        temp_ideal_max = EXCLUDED.temp_ideal_max, temp_max = EXCLUDED.temp_max,
        vpd_min = EXCLUDED.vpd_min, vpd_ideal_min = EXCLUDED.vpd_ideal_min,
        vpd_ideal_max = EXCLUDED.vpd_ideal_max, vpd_max = EXCLUDED.vpd_max,
        rh_min = EXCLUDED.rh_min, rh_ideal_min = EXCLUDED.rh_ideal_min,
        rh_ideal_max = EXCLUDED.rh_ideal_max, rh_max = EXCLUDED.rh_max,
        soil_min = EXCLUDED.soil_min, soil_ideal_min = EXCLUDED.soil_ideal_min,
        soil_ideal_max = EXCLUDED.soil_ideal_max, soil_max = EXCLUDED.soil_max,
        source = EXCLUDED.source, sort_order = EXCLUDED.sort_order, updated_at = EXCLUDED.updated_at
-- Rows from another source (later: values supplied by product) are never overwritten by the seed.
WHERE plant_species.source = EXCLUDED.source;

-- name: ListSpeciesNames :many
-- What is needed to name a plant type and to search by name; small enough to keep in memory.
SELECT key, rank, latin_name, genus, common_name FROM plant_species WHERE enabled ORDER BY sort_order, key;

-- name: SearchSpecies :many
-- One page of plant types for the picker. Without a search text everything is listed (the
-- generic type first, then by Latin name). With one, @pattern and @prefix are LIKE
-- patterns the caller has escaped, and @keys are types whose translated name matched;
-- names that start with the text come before names that merely contain it.
SELECT * FROM plant_species
WHERE enabled
  AND (@pattern::text = ''
       OR key = ANY(@keys::text[])
       OR latin_name ILIKE @pattern::text OR common_name ILIKE @pattern::text)
ORDER BY CASE WHEN @pattern::text = '' THEN 0
              WHEN latin_name ILIKE @prefix::text OR common_name ILIKE @prefix::text OR key = ANY(@keys::text[]) THEN 0
              ELSE 1 END,
         sort_order, key
LIMIT @page_limit::int OFFSET @page_offset::int;

-- name: GetSpecies :one
SELECT * FROM plant_species WHERE key = @key;

-- Devices --------------------------------------------------------------------------------

-- name: CreateDevice :one
-- A device made by the developer tools counts as switched on from this moment.
INSERT INTO devices (id, serial, model, ble_name, claim_hash, ingest_key_hash, firmware_version, is_virtual,
                     last_contact_at, created_at, updated_at)
VALUES (@id, @serial, @model, sqlc.narg('ble_name'), @claim_hash, @ingest_key_hash, sqlc.narg('firmware_version'),
        @is_virtual, @now::timestamptz, @now::timestamptz, @now::timestamptz)
RETURNING *;

-- name: TouchDeviceContact :one
-- A valid message arrived from the device itself. The first one registers the device: only
-- a monitor provisioned in AWS IoT can publish on its own topic, so its existence is proof
-- enough (plantie registers devices the same way).
INSERT INTO devices (id, serial, model, is_virtual, last_contact_at, created_at, updated_at)
VALUES (@id, @serial, @model, false, @now::timestamptz, @now::timestamptz, @now::timestamptz)
ON CONFLICT (serial) DO UPDATE
    SET last_contact_at = EXCLUDED.last_contact_at, updated_at = EXCLUDED.updated_at,
        -- what the device says it is (its hardware version), when it says so
        model = COALESCE(sqlc.narg('reported_model'), devices.model)
RETURNING *;

-- name: LastUnbindOfDevice :one
-- When the device last stopped belonging to someone (other than through the given binding).
SELECT unbound_at FROM device_bindings
WHERE device_id = @device_id AND id <> @binding_id AND unbound_at IS NOT NULL
ORDER BY unbound_at DESC LIMIT 1;

-- name: GetDeviceBySerial :one
SELECT * FROM devices WHERE serial = @serial;

-- name: LockDeviceBySerial :one
-- Serialises everything that changes who a device belongs to.
SELECT * FROM devices WHERE serial = @serial FOR UPDATE;

-- name: LockDevice :one
SELECT * FROM devices WHERE id = @id FOR UPDATE;

-- name: UpdateDeviceReport :exec
-- What the device said about itself at upload time. last_seen_at moves only when new
-- readings arrived: "offline" means no data for two hours (PRD FR-2).
UPDATE devices
SET battery_pct           = COALESCE(sqlc.narg('battery_pct'), battery_pct),
    rssi_dbm              = COALESCE(sqlc.narg('rssi_dbm'), rssi_dbm),
    firmware_version      = COALESCE(sqlc.narg('firmware_version'), firmware_version),
    reported_interval_min = COALESCE(sqlc.narg('reported_interval_min'), reported_interval_min),
    last_seen_at          = CASE WHEN @new_data::boolean THEN @now::timestamptz ELSE last_seen_at END,
    updated_at            = @now::timestamptz
WHERE id = @id;

-- name: ListDevicesForDev :many
SELECT d.id, d.serial, d.ble_name, d.model, d.is_virtual, b.user_id AS bound_user_id, u.email AS bound_email
FROM devices d
LEFT JOIN device_bindings b ON b.device_id = d.id AND b.unbound_at IS NULL
LEFT JOIN users u ON u.id = b.user_id
ORDER BY d.created_at DESC
LIMIT 200;

-- Bindings -------------------------------------------------------------------------------

-- name: GetActiveBindingForDevice :one
SELECT * FROM device_bindings WHERE device_id = @device_id AND unbound_at IS NULL;

-- name: CountActiveBindingsForUser :one
SELECT count(*) FROM device_bindings WHERE user_id = @user_id AND unbound_at IS NULL;

-- name: CreateBinding :one
INSERT INTO device_bindings (id, device_id, user_id, plant_id, name, report_interval_min, bound_at)
VALUES (@id, @device_id, @user_id, @plant_id, @name, @report_interval_min, @now::timestamptz)
RETURNING *;

-- name: ListBoundDevices :many
SELECT sqlc.embed(d), sqlc.embed(b)
FROM device_bindings b
JOIN devices d ON d.id = b.device_id
WHERE b.user_id = @user_id AND b.unbound_at IS NULL
ORDER BY b.bound_at, b.id;

-- name: GetBoundDevice :one
SELECT sqlc.embed(d), sqlc.embed(b)
FROM device_bindings b
JOIN devices d ON d.id = b.device_id
WHERE b.user_id = @user_id AND b.device_id = @device_id AND b.unbound_at IS NULL;

-- name: GetBoundDeviceForPlant :one
SELECT sqlc.embed(d), sqlc.embed(b)
FROM device_bindings b
JOIN devices d ON d.id = b.device_id
WHERE b.plant_id = @plant_id AND b.unbound_at IS NULL;

-- name: LockActiveBindingForUser :one
SELECT * FROM device_bindings
WHERE device_id = @device_id AND user_id = @user_id AND unbound_at IS NULL
FOR UPDATE;

-- name: ListActiveBindingsForUserForUpdate :many
SELECT * FROM device_bindings WHERE user_id = @user_id AND unbound_at IS NULL FOR UPDATE;

-- name: UpdateBinding :one
UPDATE device_bindings
SET name                = COALESCE(sqlc.narg('name'), name),
    report_interval_min = COALESCE(sqlc.narg('report_interval_min'), report_interval_min)
WHERE id = @id
RETURNING *;

-- name: CloseBinding :exec
UPDATE device_bindings SET unbound_at = @now::timestamptz, unbind_reason = @reason::text
WHERE id = @id AND unbound_at IS NULL;

-- name: BackdateBinding :one
-- Developer tool: lets the simulator upload readings "from before" the bind.
UPDATE device_bindings SET bound_at = LEAST(bound_at, @bound_at::timestamptz)
WHERE device_id = @device_id AND unbound_at IS NULL
RETURNING bound_at;

-- name: DeleteUserBindings :exec
DELETE FROM device_bindings WHERE user_id = @user_id;

-- Plants ---------------------------------------------------------------------------------

-- name: CreatePlant :one
INSERT INTO plants (id, user_id, name, species_key, created_at, updated_at)
VALUES (@id, @user_id, @name, @species_key, @now::timestamptz, @now::timestamptz)
RETURNING *;

-- name: GetPlantForUser :one
-- Archived plants (their device was unbound) are invisible to every read.
SELECT * FROM plants WHERE id = @id AND user_id = @user_id AND archived_at IS NULL;

-- name: ListPlantsForUser :many
SELECT * FROM plants WHERE user_id = @user_id AND archived_at IS NULL ORDER BY created_at, id;

-- name: UpdatePlant :one
UPDATE plants
SET name                      = COALESCE(sqlc.narg('name'), name),
    location                  = CASE WHEN @set_location::boolean THEN sqlc.narg('location') ELSE location END,
    species_key               = COALESCE(sqlc.narg('species_key'), species_key),
    watering_reminder_enabled = COALESCE(sqlc.narg('watering_reminder_enabled'), watering_reminder_enabled),
    watering_reminder_minute  = COALESCE(sqlc.narg('watering_reminder_minute'), watering_reminder_minute),
    updated_at                = @now::timestamptz
WHERE id = @id AND user_id = @user_id AND archived_at IS NULL
RETURNING *;

-- name: FindRestorablePlant :one
-- The plant this user had with this device, if it was unbound recently enough to still exist.
SELECT p.*
FROM plants p
JOIN device_bindings b ON b.plant_id = p.id
WHERE b.device_id = @device_id AND b.user_id = @user_id
  AND p.archived_at IS NOT NULL AND p.purge_after > @now::timestamptz
ORDER BY b.unbound_at DESC
LIMIT 1;

-- name: RestorePlant :one
UPDATE plants SET archived_at = NULL, purge_after = NULL, updated_at = @now::timestamptz
WHERE id = @id
RETURNING *;

-- name: ArchivePlant :exec
UPDATE plants SET archived_at = @now::timestamptz, purge_after = @purge_after::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND archived_at IS NULL;

-- name: DeletePlant :exec
DELETE FROM plants WHERE id = @id;

-- name: TouchPlantReading :exec
UPDATE plants
SET last_reading_at = GREATEST(COALESCE(last_reading_at, '-infinity'::timestamptz), @measured_at::timestamptz)
WHERE id = @id;

-- name: DeletePlantsDueForPurge :execrows
-- Removes plants whose retention after unbinding has passed, with their readings, reports
-- and binding history (foreign keys cascade).
DELETE FROM plants WHERE purge_after IS NOT NULL AND purge_after <= @now::timestamptz;

-- name: DeleteUserPlants :exec
DELETE FROM plants WHERE user_id = @user_id;

-- name: GetLastBindingForPlant :one
SELECT * FROM device_bindings WHERE plant_id = @plant_id ORDER BY bound_at DESC, id DESC LIMIT 1;

-- name: ResetDeviceSeen :exec
-- A new binding starts unseen: "online" must come from data uploaded under it, never from
-- what the device sent for an earlier owner.
UPDATE devices SET last_seen_at = NULL, updated_at = @now::timestamptz WHERE id = @id;
