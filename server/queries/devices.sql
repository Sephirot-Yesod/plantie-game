-- Species --------------------------------------------------------------------------------

-- name: UpsertSpecies :exec
INSERT INTO plant_species (key, latin_name, category,
                           temp_min, temp_ideal_min, temp_ideal_max, temp_max,
                           rh_min, rh_ideal_min, rh_ideal_max, rh_max,
                           soil_min, soil_ideal_min, soil_ideal_max, soil_max,
                           source, enabled, sort_order, updated_at)
VALUES (@key, sqlc.narg('latin_name'), @category,
        @temp_min, @temp_ideal_min, @temp_ideal_max, @temp_max,
        @rh_min, @rh_ideal_min, @rh_ideal_max, @rh_max,
        @soil_min, @soil_ideal_min, @soil_ideal_max, @soil_max,
        @source, true, @sort_order, @now::timestamptz)
ON CONFLICT (key) DO UPDATE
    SET latin_name = EXCLUDED.latin_name, category = EXCLUDED.category,
        temp_min = EXCLUDED.temp_min, temp_ideal_min = EXCLUDED.temp_ideal_min,
        temp_ideal_max = EXCLUDED.temp_ideal_max, temp_max = EXCLUDED.temp_max,
        rh_min = EXCLUDED.rh_min, rh_ideal_min = EXCLUDED.rh_ideal_min,
        rh_ideal_max = EXCLUDED.rh_ideal_max, rh_max = EXCLUDED.rh_max,
        soil_min = EXCLUDED.soil_min, soil_ideal_min = EXCLUDED.soil_ideal_min,
        soil_ideal_max = EXCLUDED.soil_ideal_max, soil_max = EXCLUDED.soil_max,
        source = EXCLUDED.source, sort_order = EXCLUDED.sort_order, updated_at = EXCLUDED.updated_at
-- Rows from another source (later: values supplied by product) are never overwritten by the seed.
WHERE plant_species.source = EXCLUDED.source;

-- name: ListSpecies :many
SELECT * FROM plant_species WHERE enabled ORDER BY sort_order, key;

-- name: GetSpecies :one
SELECT * FROM plant_species WHERE key = @key;

-- Devices --------------------------------------------------------------------------------

-- name: CreateDevice :one
INSERT INTO devices (id, serial, model, ble_name, claim_hash, ingest_key_hash, firmware_version, is_virtual, created_at, updated_at)
VALUES (@id, @serial, @model, sqlc.narg('ble_name'), @claim_hash, @ingest_key_hash, sqlc.narg('firmware_version'),
        @is_virtual, @now::timestamptz, @now::timestamptz)
RETURNING *;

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
