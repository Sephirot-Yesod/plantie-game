-- Free allowance ------------------------------------------------------------------------

-- name: GetDiagnosisUsage :one
SELECT COALESCE((SELECT used FROM diagnosis_usage WHERE user_id = @user_id AND period = @period), 0)::int AS used;

-- name: ChargeDiagnosisUsage :one
-- Takes one diagnosis from the month's allowance, or returns no row when it is used up.
-- Insert-or-increment in one statement: the first diagnosis of a month and ten parallel
-- requests at "4 used" both behave.
INSERT INTO diagnosis_usage AS u (user_id, period, used, updated_at)
VALUES (@user_id, @period, 1, @now::timestamptz)
ON CONFLICT (user_id, period) DO UPDATE
    SET used = u.used + 1, updated_at = EXCLUDED.updated_at
WHERE u.used < @max_used::int
RETURNING used;

-- name: DeleteUserDiagnosisUsage :exec
DELETE FROM diagnosis_usage WHERE user_id = @user_id;

-- Reports --------------------------------------------------------------------------------

-- name: FindDiagnosisByIdempotencyKey :one
SELECT * FROM diagnoses WHERE user_id = @user_id AND idempotency_key = @idempotency_key;

-- name: InsertDiagnosis :one
INSERT INTO diagnoses (id, user_id, plant_id, idempotency_key, plant_name, species_key, score, verdict,
                       report, engine_version, charged, quota_period, created_at)
VALUES (@id, @user_id, @plant_id, @idempotency_key, @plant_name, @species_key, @score, @verdict,
        @report, @engine_version, @charged, sqlc.narg('quota_period'), @now::timestamptz)
RETURNING *;

-- name: GetDiagnosisForUser :one
-- Reports of an unbound (archived) plant are not readable.
SELECT d.*
FROM diagnoses d
JOIN plants p ON p.id = d.plant_id
WHERE d.id = @id AND d.user_id = @user_id AND p.archived_at IS NULL;

-- name: ListDiagnosesForUser :many
SELECT d.*
FROM diagnoses d
JOIN plants p ON p.id = d.plant_id
WHERE d.user_id = @user_id AND p.archived_at IS NULL
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (d.created_at, d.id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY d.created_at DESC, d.id DESC
LIMIT @max_rows;

-- name: LatestDiagnosisForPlant :one
SELECT * FROM diagnoses WHERE plant_id = @plant_id ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: DeleteUserDiagnoses :exec
DELETE FROM diagnoses WHERE user_id = @user_id;
