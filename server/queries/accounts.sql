-- Users -------------------------------------------------------------------------------

-- name: GetUser :one
SELECT * FROM users WHERE id = @id;

-- name: LockUser :one
-- Serialises everything that changes what a user owns (binding, points, deletion).
SELECT * FROM users WHERE id = @id FOR UPDATE;

-- name: FindUserByEmailForUpdate :one
SELECT * FROM users WHERE email = @email::text FOR UPDATE;

-- name: FindUserByPhoneForUpdate :one
SELECT * FROM users WHERE phone = @phone::text FOR UPDATE;

-- name: CreateUser :one
INSERT INTO users (id, email, phone, language, timezone, invite_code, apple_app_account_token, created_at, updated_at)
VALUES (@id, @email, @phone, @language, @timezone, @invite_code, @apple_app_account_token, @now::timestamptz, @now::timestamptz)
RETURNING *;

-- name: UpdateUserProfile :one
UPDATE users
SET nickname         = CASE WHEN @set_nickname::boolean THEN sqlc.narg('nickname') ELSE nickname END,
    language         = COALESCE(sqlc.narg('language'), language),
    temperature_unit = COALESCE(sqlc.narg('temperature_unit'), temperature_unit),
    timezone         = COALESCE(sqlc.narg('timezone'), timezone),
    updated_at       = @now::timestamptz
WHERE id = @id
RETURNING *;

-- name: SetUserAvatar :one
UPDATE users SET avatar_key = sqlc.narg('avatar_key'), updated_at = @now::timestamptz WHERE id = @id RETURNING *;

-- name: TouchUserSeen :exec
UPDATE users SET last_seen_at = @now::timestamptz WHERE id = @id;

-- name: MarkUserPendingDeletion :one
UPDATE users
SET status = 'pending_deletion', deletion_requested_at = @now::timestamptz, purge_after = @purge_after::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND status = 'active'
RETURNING *;

-- name: WithdrawUserDeletion :one
UPDATE users
SET status = 'active', deletion_requested_at = NULL, purge_after = NULL, updated_at = @now::timestamptz
WHERE id = @id AND status = 'pending_deletion'
RETURNING *;

-- name: ListUsersDueForPurge :many
SELECT id FROM users
WHERE status = 'pending_deletion' AND purge_after <= @now::timestamptz
ORDER BY purge_after
LIMIT @max_rows;

-- name: AnonymiseUser :one
-- The row stays as a tombstone so later records (orders) keep a valid key.
UPDATE users
SET status = 'deleted', email = NULL, phone = NULL, nickname = NULL, avatar_key = NULL,
    invite_code = NULL, apple_app_account_token = NULL, timezone = 'UTC', language = 'en',
    temperature_unit = 'celsius', deletion_requested_at = NULL, purge_after = NULL,
    last_seen_at = NULL, deleted_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE id = @id AND status = 'pending_deletion' AND purge_after <= @now::timestamptz
RETURNING id;

-- Installations ------------------------------------------------------------------------

-- name: ClearPushTokenElsewhere :exec
-- A token belongs to one install; after a reinstall the old row must let go of it.
UPDATE installations SET push_token = NULL, push_environment = NULL
WHERE push_token = @push_token::text AND id <> @id;

-- name: UpsertInstallation :one
INSERT INTO installations (id, user_id, platform, app_version, os_version, device_model, locale, timezone,
                           push_token, push_environment, push_authorization,
                           first_seen_at, first_signed_in_at, last_seen_at)
VALUES (@id, sqlc.narg('user_id'), @platform, sqlc.narg('app_version'), sqlc.narg('os_version'),
        sqlc.narg('device_model'), sqlc.narg('locale'), sqlc.narg('timezone'),
        sqlc.narg('push_token'), sqlc.narg('push_environment'), sqlc.narg('push_authorization'),
        @now::timestamptz, CASE WHEN sqlc.narg('user_id')::uuid IS NULL THEN NULL ELSE @now::timestamptz END, @now::timestamptz)
ON CONFLICT (id) DO UPDATE
    SET user_id            = COALESCE(EXCLUDED.user_id, installations.user_id),
        platform           = EXCLUDED.platform,
        app_version        = COALESCE(EXCLUDED.app_version, installations.app_version),
        os_version         = COALESCE(EXCLUDED.os_version, installations.os_version),
        device_model       = COALESCE(EXCLUDED.device_model, installations.device_model),
        locale             = COALESCE(EXCLUDED.locale, installations.locale),
        timezone           = COALESCE(EXCLUDED.timezone, installations.timezone),
        push_token         = COALESCE(EXCLUDED.push_token, installations.push_token),
        push_environment   = COALESCE(EXCLUDED.push_environment, installations.push_environment),
        push_authorization = COALESCE(EXCLUDED.push_authorization, installations.push_authorization),
        first_signed_in_at = COALESCE(installations.first_signed_in_at, EXCLUDED.first_signed_in_at),
        last_seen_at       = EXCLUDED.last_seen_at
RETURNING *;

-- name: GetInstallation :one
SELECT * FROM installations WHERE id = @id;

-- name: LinkInstallation :exec
-- Creates the row when the app signs in before it ever registered the install.
INSERT INTO installations (id, user_id, platform, first_seen_at, first_signed_in_at, last_seen_at)
VALUES (@id, @user_id::uuid, 'ios', @now::timestamptz, @now::timestamptz, @now::timestamptz)
ON CONFLICT (id) DO UPDATE
    SET user_id            = EXCLUDED.user_id,
        first_signed_in_at = COALESCE(installations.first_signed_in_at, EXCLUDED.first_signed_in_at),
        last_seen_at       = EXCLUDED.last_seen_at;

-- name: UnlinkInstallation :exec
UPDATE installations SET user_id = NULL WHERE id = @id AND user_id = @user_id::uuid;

-- name: UnlinkUserInstallations :exec
UPDATE installations SET user_id = NULL WHERE user_id = @user_id::uuid;

-- Sign-in codes ------------------------------------------------------------------------

-- name: IssueOTP :one
-- One statement decides whether a new code may be sent: the 60 s cooldown, the lock after
-- too many wrong codes and the daily cap are all in the WHERE of the upsert, so parallel
-- requests cannot slip past them. No row returned = not allowed (see GetOTP for why).
INSERT INTO auth_otps AS o (identifier, challenge_id, code_hmac, expires_at, attempts, consumed_at,
                            last_sent_at, window_started_at, sends_in_window, locked_until, updated_at)
VALUES (@identifier, @challenge_id, @code_hmac, @expires_at::timestamptz, 0, NULL, @now::timestamptz, @now::timestamptz, 1, NULL, @now::timestamptz)
ON CONFLICT (identifier) DO UPDATE
    SET challenge_id      = EXCLUDED.challenge_id,
        code_hmac         = EXCLUDED.code_hmac,
        expires_at        = EXCLUDED.expires_at,
        attempts          = 0,
        consumed_at       = NULL,
        locked_until      = NULL,
        last_sent_at      = EXCLUDED.last_sent_at,
        window_started_at = CASE WHEN o.window_started_at <= @window_cutoff::timestamptz THEN EXCLUDED.window_started_at ELSE o.window_started_at END,
        sends_in_window   = CASE WHEN o.window_started_at <= @window_cutoff::timestamptz THEN 1 ELSE o.sends_in_window + 1 END,
        updated_at        = EXCLUDED.updated_at
WHERE o.last_sent_at <= @cooldown_cutoff::timestamptz
  AND (o.locked_until IS NULL OR o.locked_until <= @now::timestamptz)
  AND (o.window_started_at <= @window_cutoff::timestamptz OR o.sends_in_window < @max_sends)
RETURNING challenge_id;

-- name: GetOTP :one
SELECT * FROM auth_otps WHERE identifier = @identifier;

-- name: GetOTPByChallenge :one
SELECT * FROM auth_otps WHERE challenge_id = @challenge_id;

-- name: ExpireOTP :exec
-- Used when delivery failed: the code can never be used and a new one may be sent at once.
UPDATE auth_otps
SET expires_at = @now::timestamptz, last_sent_at = @cooldown_cutoff::timestamptz, sends_in_window = GREATEST(sends_in_window - 1, 0), updated_at = @now::timestamptz
WHERE challenge_id = @challenge_id;

-- name: CountOTPAttempt :one
-- Takes one of the allowed guesses. Parallel guesses queue on the row, so exactly
-- max_attempts of them ever get to compare a code.
UPDATE auth_otps
SET attempts = attempts + 1, updated_at = @now::timestamptz
WHERE challenge_id = @challenge_id
  AND consumed_at IS NULL
  AND expires_at > @now::timestamptz
  AND attempts < @max_attempts
  AND (locked_until IS NULL OR locked_until <= @now::timestamptz)
RETURNING identifier, code_hmac, attempts;

-- name: LockOTP :exec
UPDATE auth_otps SET locked_until = @locked_until::timestamptz, expires_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE challenge_id = @challenge_id;

-- name: ConsumeOTP :execrows
UPDATE auth_otps SET consumed_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE challenge_id = @challenge_id AND consumed_at IS NULL;

-- name: DeleteOTP :exec
DELETE FROM auth_otps WHERE identifier = @identifier;

-- name: DeleteStaleOTPs :execrows
DELETE FROM auth_otps WHERE updated_at < @before::timestamptz;

-- Rate limits --------------------------------------------------------------------------

-- name: HitRateLimit :one
INSERT INTO rate_limits (key, window_start, count)
VALUES (@key, @window_start::timestamptz, 1)
ON CONFLICT (key, window_start) DO UPDATE SET count = rate_limits.count + 1
RETURNING count;

-- name: DeleteOldRateLimits :execrows
DELETE FROM rate_limits WHERE window_start < @before::timestamptz;

-- Sessions -----------------------------------------------------------------------------

-- name: CreateSession :exec
INSERT INTO sessions (id, user_id, refresh_hash, expires_at, absolute_expires_at, installation_id, ip, created_at, last_used_at)
VALUES (@id, @user_id, @refresh_hash, @expires_at::timestamptz, @absolute_expires_at::timestamptz, sqlc.narg('installation_id'), sqlc.narg('ip'), @now::timestamptz, @now::timestamptz);

-- name: LockSession :one
SELECT * FROM sessions WHERE id = @id FOR UPDATE;

-- name: RotateSession :exec
UPDATE sessions
SET prev_refresh_hash = refresh_hash, refresh_hash = @refresh_hash, rotated_at = @now::timestamptz,
    expires_at = @expires_at::timestamptz, last_used_at = @now::timestamptz
WHERE id = @id;

-- name: RevokeSession :execrows
UPDATE sessions SET revoked_at = @now::timestamptz, revoke_reason = @reason::text
WHERE id = @id AND revoked_at IS NULL;

-- name: RevokeUserSessions :execrows
UPDATE sessions SET revoked_at = @now::timestamptz, revoke_reason = @reason::text
WHERE user_id = @user_id AND revoked_at IS NULL;

-- name: GetSessionPrincipal :one
-- The one query behind every authenticated request: the session must still be valid and
-- the account must still exist, so sign-out, deletion and role changes apply at once.
SELECT s.id AS session_id, s.user_id, s.revoked_at, s.expires_at, s.installation_id,
       u.status, u.role, u.language, u.timezone, u.temperature_unit
FROM sessions s
JOIN users u ON u.id = s.user_id
WHERE s.id = @id;

-- name: DeleteDeadSessions :execrows
-- Sessions that expired or were revoked long enough ago to be of no further use.
DELETE FROM sessions
WHERE (revoked_at IS NOT NULL AND revoked_at < @before::timestamptz)
   OR expires_at < @before::timestamptz;

-- name: DeleteUserSessions :exec
DELETE FROM sessions WHERE user_id = @user_id;

-- Membership ---------------------------------------------------------------------------

-- name: ListActiveEntitlements :many
SELECT * FROM entitlements
WHERE user_id = @user_id AND kind = @kind
  AND starts_at <= @now::timestamptz AND (ends_at IS NULL OR ends_at > @now::timestamptz) AND revoked_at IS NULL;

-- name: UpsertEntitlement :one
INSERT INTO entitlements (id, user_id, kind, source, source_ref, starts_at, ends_at, sandbox, metadata, created_at, updated_at)
VALUES (@id, @user_id, @kind, @source, @source_ref, @starts_at, sqlc.narg('ends_at'), @sandbox, @metadata, @now::timestamptz, @now::timestamptz)
ON CONFLICT (source, source_ref) DO UPDATE
    SET user_id = EXCLUDED.user_id, starts_at = EXCLUDED.starts_at, ends_at = EXCLUDED.ends_at,
        revoked_at = NULL, revoke_reason = NULL, updated_at = EXCLUDED.updated_at
RETURNING *;

-- name: RevokeEntitlementsBySource :execrows
UPDATE entitlements SET revoked_at = @now::timestamptz, revoke_reason = @reason::text, updated_at = @now::timestamptz
WHERE user_id = @user_id AND source = @source AND revoked_at IS NULL;

-- name: DeleteUserEntitlements :exec
DELETE FROM entitlements WHERE user_id = @user_id;

-- Points -------------------------------------------------------------------------------

-- name: GetEarnRule :one
SELECT * FROM points_earn_rules WHERE code = @code;

-- name: EnsurePointsAccount :exec
INSERT INTO points_accounts (user_id, updated_at) VALUES (@user_id, @now::timestamptz) ON CONFLICT (user_id) DO NOTHING;

-- name: LockPointsAccount :one
SELECT * FROM points_accounts WHERE user_id = @user_id FOR UPDATE;

-- name: GetPointsBalance :one
SELECT COALESCE((SELECT balance FROM points_accounts WHERE user_id = @user_id), 0)::bigint AS balance;

-- name: FindLedgerByDedupe :one
SELECT id FROM points_ledger WHERE user_id = @user_id AND dedupe_key = @dedupe_key::text;

-- name: CountLedgerByReason :one
SELECT count(*) FROM points_ledger WHERE user_id = @user_id AND reason_code = @reason_code AND entry_type = 'earn';

-- name: InsertRewardClaim :execrows
INSERT INTO reward_claims (claim_key, user_id, created_at) VALUES (@claim_key, sqlc.narg('user_id'), @now::timestamptz)
ON CONFLICT (claim_key) DO NOTHING;

-- name: InsertPointsLot :exec
INSERT INTO points_lots (id, user_id, source, rule_code, amount, remaining, earned_at, expires_at, created_at)
VALUES (@id, @user_id, @source, sqlc.narg('rule_code'), @amount, @amount, @now::timestamptz, @expires_at::timestamptz, @now::timestamptz);

-- name: CreditPointsAccount :one
UPDATE points_accounts
SET balance = balance + @amount, lifetime_earned = lifetime_earned + @amount, updated_at = @now::timestamptz
WHERE user_id = @user_id
RETURNING balance;

-- name: InsertPointsLedger :exec
INSERT INTO points_ledger (id, user_id, entry_type, amount, balance_after, reason_code, ref_type, ref_id, lot_id, dedupe_key, created_at)
VALUES (@id, @user_id, @entry_type, @amount, @balance_after, @reason_code, sqlc.narg('ref_type'), sqlc.narg('ref_id'),
        sqlc.narg('lot_id'), sqlc.narg('dedupe_key'), @now::timestamptz);

-- name: ListPointsLedger :many
SELECT l.id, l.entry_type, l.amount, l.balance_after, l.reason_code, l.created_at, lot.expires_at AS lot_expires_at
FROM points_ledger l
LEFT JOIN points_lots lot ON lot.id = l.lot_id AND l.entry_type = 'earn'
WHERE l.user_id = @user_id
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (l.created_at, l.id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY l.created_at DESC, l.id DESC
LIMIT @max_rows;

-- name: DeleteUserPoints :exec
WITH ledger AS (DELETE FROM points_ledger WHERE points_ledger.user_id = @user_id),
     lots AS (DELETE FROM points_lots WHERE points_lots.user_id = @user_id)
DELETE FROM points_accounts WHERE points_accounts.user_id = @user_id;

-- name: DetachUserRewardClaims :exec
-- Claims keep working as "already used" guards (e.g. one bonus per monitor) but no longer
-- point at a person.
UPDATE reward_claims SET user_id = NULL WHERE user_id = @user_id::uuid;

-- Events -------------------------------------------------------------------------------

-- name: InsertEvent :exec
INSERT INTO events (id, name, user_id, installation_id, props, created_at)
VALUES (@id, @name, sqlc.narg('user_id'), sqlc.narg('installation_id'), @props, @now::timestamptz);

-- name: DetachUserEvents :exec
UPDATE events SET user_id = NULL, props = '{}' WHERE user_id = @user_id::uuid;

-- name: CountEvents :one
SELECT count(*) FROM events WHERE name = @name;
