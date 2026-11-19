-- The monitors are the hardware of the older plantie system: they report through AWS IoT
-- whether or not anyone owns them yet, and are bound by their id alone. last_contact_at is
-- the last time a valid message arrived from the device itself. (last_seen_at stays "new
-- readings under the current binding", which is what "online" means to the owner.)

-- +goose Up
ALTER TABLE devices ADD COLUMN last_contact_at timestamptz(0);

-- +goose Down
ALTER TABLE devices DROP COLUMN last_contact_at;
