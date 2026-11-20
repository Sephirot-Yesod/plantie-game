-- name: ListLocales :many
SELECT code, name, is_default, enabled, sort_order
FROM i18n_locales
ORDER BY is_default DESC, sort_order, code;

-- name: UpsertLocale :exec
INSERT INTO i18n_locales (code, name, is_default, enabled, sort_order)
VALUES (@code, @name, @is_default, true, @sort_order)
ON CONFLICT (code) DO UPDATE SET name = EXCLUDED.name, sort_order = EXCLUDED.sort_order;

-- name: ListMessages :many
SELECT locale, key, value
FROM i18n_messages
ORDER BY locale, key;

-- name: UpsertSeedMessage :exec
-- Seed rows never overwrite text that operations edited (source = 'admin').
INSERT INTO i18n_messages (locale, key, value, source, updated_at)
VALUES (@locale, @key, @value, 'seed', @now::timestamptz)
ON CONFLICT (locale, key) DO UPDATE
    SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
WHERE i18n_messages.source = 'seed'
  AND i18n_messages.value IS DISTINCT FROM EXCLUDED.value;

-- name: UpsertAdminMessage :exec
INSERT INTO i18n_messages (locale, key, value, source, updated_at)
VALUES (@locale, @key, @value, 'admin', @now::timestamptz)
ON CONFLICT (locale, key) DO UPDATE
    SET value = EXCLUDED.value, source = 'admin', updated_at = EXCLUDED.updated_at;

-- name: DeleteMessage :execrows
DELETE FROM i18n_messages WHERE locale = @locale AND key = @key;

-- name: DeleteStaleSeedMessages :execrows
-- Removes seed rows whose key is no longer in the seed files for that locale.
DELETE FROM i18n_messages
WHERE locale = @locale
  AND source = 'seed'
  AND NOT (key = ANY (@keep_keys::text[]));

-- name: GetSetting :one
SELECT value FROM settings WHERE key = @key;

-- name: PutSetting :exec
INSERT INTO settings (key, value, updated_at)
VALUES (@key, @value, @now::timestamptz)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at;

-- name: InsertSettingIfAbsent :exec
INSERT INTO settings (key, value, updated_at)
VALUES (@key, @value, @now::timestamptz)
ON CONFLICT (key) DO NOTHING;

-- name: LockSetting :one
-- Read in order to change: the row stays locked until the transaction ends.
SELECT value FROM settings WHERE key = @key FOR UPDATE;

-- name: DeleteSettingsByPrefix :exec
DELETE FROM settings WHERE starts_with(key, @prefix::text);
