-- The monitor's face: which one is attached, what it should show, and getting that to the
-- monitor (see migrations/00008_monitor_face.sql).

-- name: LockFaceChanges :exec
-- One at a time for everything that changes which face sits on which monitor: a face moved
-- from one monitor to another touches the rows of both.
SELECT pg_advisory_xact_lock(hashtext('plantemoji:face_changes'));

-- name: GetDevice :one
SELECT * FROM devices WHERE id = @id;

-- name: GetDeviceFace :one
SELECT * FROM device_faces WHERE device_id = @device_id;

-- name: GetFaceHolder :one
-- The other monitor that carries this face, if one does.
SELECT * FROM device_faces WHERE face_id = @face_id AND device_id <> @device_id;

-- name: DetachFaceFromOthers :many
-- The face was moved here from another monitor, which has none now. That monitor remembers
-- the moment: a message it sent earlier, arriving late, must not take the face back.
UPDATE device_faces
SET face_id = NULL, reported_at = GREATEST(reported_at, @at::timestamptz), updated_at = @now::timestamptz
WHERE face_id = @face_id AND device_id <> @device_id
RETURNING device_id;

-- name: UpsertDeviceFace :one
INSERT INTO device_faces (device_id, face_id, epoch, power_mode, reported_at, evaluation_id, binding_id, updated_at)
VALUES (@device_id, sqlc.narg('face_id'), @epoch, @power_mode, @reported_at::timestamptz, @evaluation_id, @binding_id,
        @now::timestamptz)
ON CONFLICT (device_id) DO UPDATE
    SET face_id = EXCLUDED.face_id, epoch = EXCLUDED.epoch, power_mode = EXCLUDED.power_mode,
        reported_at = EXCLUDED.reported_at, evaluation_id = EXCLUDED.evaluation_id,
        binding_id = EXCLUDED.binding_id, updated_at = EXCLUDED.updated_at
RETURNING *;

-- name: GetFaceDisplay :one
SELECT * FROM face_displays WHERE face_id = @face_id;

-- name: UpsertFaceDisplay :one
-- The caller read the row under LockFaceChanges and decided the revision.
INSERT INTO face_displays (face_id, device_id, binding_id, plant_id, epoch, emoji, severity, revision, source_at,
                           created_at, updated_at)
VALUES (@face_id, @device_id, @binding_id, @plant_id, @epoch, @emoji, @severity, @revision, @source_at::timestamptz,
        @now::timestamptz, @now::timestamptz)
ON CONFLICT (face_id) DO UPDATE
    SET device_id = EXCLUDED.device_id, binding_id = EXCLUDED.binding_id, plant_id = EXCLUDED.plant_id,
        epoch = EXCLUDED.epoch, emoji = EXCLUDED.emoji, severity = EXCLUDED.severity, revision = EXCLUDED.revision,
        source_at = EXCLUDED.source_at, updated_at = EXCLUDED.updated_at
RETURNING *;

-- name: ForgetDisplaysOfDevice :exec
-- The binding ended: what was computed for it is not shown or sent any more. The rows stay
-- for their revision counters.
UPDATE face_displays SET binding_id = NULL, plant_id = NULL, updated_at = @now::timestamptz
WHERE device_id = @device_id AND binding_id IS NOT NULL;

-- name: GetCurrentDisplay :one
-- What the face on this monitor should show now. There is an answer only for the face that
-- is attached, in the epoch of that attachment, computed under the binding that is active.
SELECT d.face_id, d.epoch, d.emoji, d.severity, d.revision, d.source_at, d.updated_at,
       d.binding_id, f.power_mode, f.reported_at
FROM device_faces f
JOIN face_displays d ON d.face_id = f.face_id AND d.device_id = f.device_id AND d.epoch = f.epoch
JOIN device_bindings b ON b.id = d.binding_id AND b.device_id = f.device_id AND b.unbound_at IS NULL
WHERE f.device_id = @device_id;

-- Delivery to a monitor that is plugged in -------------------------------------------------

-- name: RequestDisplayDelivery :exec
-- Asks for the current command to be sent. A delivery that is on its way keeps its state:
-- the higher generation tells the sender to go again when it is done.
INSERT INTO display_deliveries (device_id, generation, status, attempts, next_attempt_at, updated_at)
VALUES (@device_id, 1, 'pending', 0, @now::timestamptz, @now::timestamptz)
ON CONFLICT (device_id) DO UPDATE
    SET generation      = display_deliveries.generation + 1,
        status          = CASE WHEN display_deliveries.status = 'sending' THEN 'sending' ELSE 'pending' END,
        attempts        = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.attempts ELSE 0 END,
        next_attempt_at = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.next_attempt_at
                               ELSE EXCLUDED.next_attempt_at END,
        locked_at       = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.locked_at END,
        sent_generation = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.sent_generation END,
        sent_epoch      = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.sent_epoch END,
        sent_revision   = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.sent_revision END,
        sent_face_id    = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.sent_face_id END,
        published_at    = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.published_at END,
        acked_at        = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.acked_at END,
        ack_status      = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.ack_status END,
        last_error      = CASE WHEN display_deliveries.status = 'sending' THEN display_deliveries.last_error END,
        updated_at      = EXCLUDED.updated_at;

-- name: CancelDisplayDelivery :exec
-- The target is gone (the face was taken off or moved, the monitor runs on battery now, or
-- the binding ended): stop sending and stop waiting. Nothing is claimed about the screen.
UPDATE display_deliveries
SET generation = generation + 1, status = 'failed', attempts = 0, next_attempt_at = NULL, locked_at = NULL,
    sent_generation = NULL, sent_epoch = NULL, sent_revision = NULL, sent_face_id = NULL, published_at = NULL,
    acked_at = NULL, ack_status = NULL, last_error = @reason, updated_at = @now::timestamptz
WHERE device_id = @device_id AND status IN ('pending', 'sending', 'waiting_ack');

-- name: ExpireUnacknowledgedDeliveries :execrows
-- Published as often as allowed and never acknowledged.
UPDATE display_deliveries
SET status = 'failed', next_attempt_at = NULL, locked_at = NULL,
    last_error = 'the monitor did not acknowledge', updated_at = @now::timestamptz
WHERE status = 'waiting_ack' AND next_attempt_at <= @now::timestamptz AND attempts >= @max_attempts::int;

-- name: ClaimDisplayDelivery :one
-- Takes the next delivery that is due: a new request, one whose sender died, or one the
-- monitor has not acknowledged in time.
UPDATE display_deliveries
SET status = 'sending', attempts = attempts + 1, locked_at = @now::timestamptz, last_error = NULL,
    updated_at = @now::timestamptz
WHERE device_id = (
    SELECT c.device_id FROM display_deliveries c
    WHERE (c.status = 'pending' AND c.next_attempt_at <= @now::timestamptz)
       OR (c.status = 'sending' AND c.locked_at <= @stale_before::timestamptz)
       OR (c.status = 'waiting_ack' AND c.next_attempt_at <= @now::timestamptz AND c.attempts < @max_attempts::int)
    ORDER BY c.next_attempt_at NULLS FIRST, c.device_id
    LIMIT 1
    FOR UPDATE SKIP LOCKED)
RETURNING *;

-- name: MarkDisplayDeliveryPublished :execrows
-- AWS IoT took the message. That is not the screen: the monitor has until the deadline to
-- acknowledge.
UPDATE display_deliveries
SET status = 'waiting_ack', locked_at = NULL, sent_generation = generation, sent_epoch = @epoch,
    sent_revision = @revision, sent_face_id = @face_id, published_at = @now::timestamptz, acked_at = NULL,
    ack_status = NULL, next_attempt_at = @deadline::timestamptz, last_error = NULL, updated_at = @now::timestamptz
WHERE device_id = @device_id AND status = 'sending' AND attempts = @attempts AND locked_at = @locked_at::timestamptz
  AND generation = @generation;

-- name: RestartDisplayDelivery :execrows
-- A newer request arrived while this one was being sent: send again.
UPDATE display_deliveries
SET status = 'pending', attempts = 0, next_attempt_at = @now::timestamptz, locked_at = NULL, sent_generation = NULL,
    sent_epoch = NULL, sent_revision = NULL, sent_face_id = NULL, published_at = NULL, acked_at = NULL,
    ack_status = NULL, last_error = NULL, updated_at = @now::timestamptz
WHERE device_id = @device_id AND status = 'sending' AND attempts = @attempts AND locked_at = @locked_at::timestamptz
  AND generation <> @generation;

-- name: FinishDisplayDeliveryAttempt :execrows
-- The attempt did not get the message out: try again later, or give up.
UPDATE display_deliveries
SET status = @status, next_attempt_at = sqlc.narg('next_attempt_at'), locked_at = NULL,
    last_error = @last_error, updated_at = @now::timestamptz
WHERE device_id = @device_id AND status = 'sending' AND attempts = @attempts AND locked_at = @locked_at::timestamptz
  AND generation = @generation;

-- name: LockDisplayDelivery :one
SELECT * FROM display_deliveries WHERE device_id = @device_id FOR UPDATE;

-- name: GetDisplayDelivery :one
SELECT * FROM display_deliveries WHERE device_id = @device_id;

-- name: RecordDisplayAck :exec
UPDATE display_deliveries
SET status = @status, locked_at = NULL, acked_at = @now::timestamptz, ack_status = @ack_status,
    next_attempt_at = NULL, last_error = sqlc.narg('last_error'), updated_at = @now::timestamptz
WHERE device_id = @device_id;

-- The shadow a battery-powered monitor reads --------------------------------------------------

-- name: RequestShadowSync :exec
-- Something the document depends on may have changed: look again.
INSERT INTO display_shadows (device_id, generation, revision, payload, status, next_attempt_at, updated_at)
VALUES (@device_id, 1, 0, '{}', 'pending', @now::timestamptz, @now::timestamptz)
ON CONFLICT (device_id) DO UPDATE
    SET generation = display_shadows.generation + 1, next_attempt_at = EXCLUDED.next_attempt_at,
        updated_at = EXCLUDED.updated_at;

-- name: ClaimDisplayShadow :one
UPDATE display_shadows
SET locked_at = @now::timestamptz, updated_at = @now::timestamptz
WHERE device_id = (
    SELECT c.device_id FROM display_shadows c
    WHERE c.next_attempt_at <= @now::timestamptz
      AND (c.locked_at IS NULL OR c.locked_at <= @stale_before::timestamptz)
    ORDER BY c.next_attempt_at, c.device_id
    LIMIT 1
    FOR UPDATE SKIP LOCKED)
RETURNING *;

-- name: SetShadowTarget :exec
-- The document changed: a new revision that has not been written to the cloud yet.
UPDATE display_shadows
SET revision = @revision, payload = @payload, status = 'pending', published_at = NULL, published_revision = NULL,
    confirmed_at = NULL, device_result = NULL, last_error = NULL, updated_at = @now::timestamptz
WHERE device_id = @device_id;

-- name: FinishShadowSync :execrows
-- Records what a look at the cloud found. Nothing is recorded if someone asked to look
-- again in the meantime: that request keeps its time.
UPDATE display_shadows
SET status = @status, next_attempt_at = sqlc.narg('next_attempt_at'), locked_at = NULL,
    published_at = sqlc.narg('published_at'), published_revision = sqlc.narg('published_revision'),
    confirmed_at = sqlc.narg('confirmed_at'), device_result = sqlc.narg('device_result'), last_error = NULL,
    updated_at = @now::timestamptz
WHERE device_id = @device_id AND generation = @generation AND revision = @revision;

-- name: ReleaseShadowSync :exec
-- Unlocks after a look that could not be recorded or failed; a failure is tried again later.
UPDATE display_shadows
SET locked_at = NULL,
    next_attempt_at = CASE WHEN generation = @generation THEN sqlc.narg('next_attempt_at')::timestamptz
                           ELSE next_attempt_at END,
    last_error = sqlc.narg('last_error'), updated_at = @now::timestamptz
WHERE device_id = @device_id;

-- name: GetDisplayShadow :one
SELECT * FROM display_shadows WHERE device_id = @device_id;
