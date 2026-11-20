package display

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Delivery to a monitor that is plugged in.
//
// One row per monitor says what is under way (see migrations/00008_monitor_face.sql):
//
//	pending → sending → waiting_ack → succeeded
//	                 ↘ pending (the publish failed: again after a pause)
//	                               ↘ sending (no acknowledgement in time: published again)
//	                               ↘ failed  (the monitor said so, or never answered)
//
// That AWS IoT took the message proves nothing about the screen, so a delivery only
// succeeds when the monitor acknowledges that it wrote to the face.

// Delivery statuses.
const (
	DeliveryPending   = "pending"
	DeliverySending   = "sending"
	DeliveryWaiting   = "waiting_ack"
	DeliverySucceeded = "succeeded"
	DeliveryFailed    = "failed"
)

const (
	// publishTimeout bounds one call to the broker.
	publishTimeout = 30 * time.Second
	// sendingStaleAfter is when a delivery whose sender has not reported back is taken over.
	sendingStaleAfter = 5 * time.Minute
)

// DeliverDue publishes the commands that are due, at most max of them, and returns how
// many it handled.
func (s *Service) DeliverDue(ctx context.Context, max int) (int, error) {
	if s.Link == nil {
		return 0, nil
	}
	handled := 0
	for handled < max && ctx.Err() == nil {
		now := s.Clock.Now()
		q := s.DB.Q()
		if _, err := q.ExpireUnacknowledgedDeliveries(ctx, db.ExpireUnacknowledgedDeliveriesParams{
			Now: now, MaxAttempts: int32(s.Cfg.DisplayMaxAttempts),
		}); err != nil {
			return handled, err
		}
		job, err := q.ClaimDisplayDelivery(ctx, db.ClaimDisplayDeliveryParams{
			Now: now, StaleBefore: now.Add(-sendingStaleAfter), MaxAttempts: int32(s.Cfg.DisplayMaxAttempts),
		})
		if pg.NoRows(err) {
			break
		}
		if err != nil {
			return handled, err
		}
		handled++
		if err := s.deliver(ctx, job); err != nil {
			return handled, err
		}
	}
	return handled, nil
}

// CurrentCommand returns the command for the face on a monitor that is plugged in, and the
// topic it goes to. It is nil when there is nothing to send: no face, no mood computed
// under the present binding, or a monitor on battery.
func (s *Service) CurrentCommand(ctx context.Context, q *db.Queries, dev db.Device) (*Command, string, error) {
	current, err := q.GetCurrentDisplay(ctx, dev.ID)
	if pg.NoRows(err) || (err == nil && current.PowerMode != PowerActive) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	cmd := newCommand(dev.Serial, current)
	return &cmd, DisplayTopic(s.Cfg.IoTTopicPrefix, dev.Serial), nil
}

// deliver publishes one claimed delivery and records what happened. The database is not
// held while the broker is called.
func (s *Service) deliver(ctx context.Context, job db.DisplayDelivery) error {
	q := s.DB.Q()
	dev, err := q.GetDevice(ctx, job.DeviceID)
	if err != nil {
		return err
	}
	cmd, topic, err := s.CurrentCommand(ctx, q, dev)
	if err != nil {
		return err
	}
	var publishErr error
	if cmd != nil {
		payload, err := json.Marshal(cmd)
		if err != nil {
			return err
		}
		callCtx, cancel := context.WithTimeout(ctx, publishTimeout)
		publishErr = s.Link.Publish(callCtx, topic, payload)
		cancel()
	}

	now := s.Clock.Now()
	lockedAt := time.Time{}
	if job.LockedAt != nil {
		lockedAt = *job.LockedAt
	}
	return s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		// A request that arrived while this one was on its way wins: whatever happened to
		// this attempt, the newer state is sent next.
		restarted, err := q.RestartDisplayDelivery(ctx, db.RestartDisplayDeliveryParams{
			DeviceID: job.DeviceID, Attempts: job.Attempts, LockedAt: lockedAt, Generation: job.Generation, Now: now,
		})
		if err != nil || restarted > 0 {
			return err
		}
		finish := db.FinishDisplayDeliveryAttemptParams{
			DeviceID: job.DeviceID, Attempts: job.Attempts, LockedAt: lockedAt, Generation: job.Generation, Now: now,
			Status: DeliveryFailed,
		}
		switch {
		case cmd == nil:
			finish.LastError = text("there is nothing to show on this monitor")
		case publishErr != nil:
			finish.LastError = text(bounded("publishing failed: " + publishErr.Error()))
			if int(job.Attempts) < s.Cfg.DisplayMaxAttempts {
				retryAt := now.Add(s.Cfg.DisplayRetry)
				finish.Status, finish.NextAttemptAt = DeliveryPending, &retryAt
			}
			s.Log.Warn("a display message could not be published", "device", dev.Serial, "attempt", job.Attempts, "err", publishErr)
		default:
			_, err := q.MarkDisplayDeliveryPublished(ctx, db.MarkDisplayDeliveryPublishedParams{
				DeviceID: job.DeviceID, Attempts: job.Attempts, LockedAt: lockedAt, Generation: job.Generation, Now: now,
				Epoch: uuidPtr(cmd.BindingEpoch), Revision: &cmd.Revision, FaceID: &cmd.SubDeviceID,
				Deadline: now.Add(s.Cfg.DisplayAckTimeout),
			})
			return err
		}
		_, err = q.FinishDisplayDeliveryAttempt(ctx, finish)
		return err
	})
}

// Results of an acknowledgement.
const (
	AckResultSucceeded = "succeeded" // the delivery is done
	AckResultFailed    = "failed"    // the monitor could not write to the face
	AckResultDuplicate = "duplicate" // said before
	AckResultIgnored   = "ignored"   // about a command that is not the current one any more
	AckResultRetry     = "retry"     // arrived before the publish was recorded: look again shortly
)

// AckOutcome is what HandleAck did with an acknowledgement.
type AckOutcome struct {
	Result   string `json:"result"`
	DeviceID string `json:"device_id"`
	Revision int64  `json:"revision"`
	Status   string `json:"status"`
}

// Done reports whether the message is finished with and can leave the queue.
func (o AckOutcome) Done() bool { return o.Result != AckResultRetry }

// HandleAck processes the body of one message from the acknowledgement queue. An
// *InvalidError means the message never will be accepted; any other error is a fault on
// this side.
func (s *Service) HandleAck(ctx context.Context, body []byte) (AckOutcome, error) {
	ack, err := ParseAck(body, s.Cfg.IoTTopicPrefix)
	if err != nil {
		return AckOutcome{}, err
	}
	out := AckOutcome{Result: AckResultIgnored, DeviceID: ack.DeviceID, Revision: ack.Revision, Status: ack.Status}
	now := s.Clock.Now()
	err = s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		dev, err := q.GetDeviceBySerial(ctx, ack.DeviceID)
		if pg.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		job, err := q.LockDisplayDelivery(ctx, dev.ID)
		if pg.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if job.Status == DeliverySending && job.SentEpoch == nil {
			// A quick monitor: the sender has not written down yet what it published.
			out.Result = AckResultRetry
			return nil
		}
		// Only the command that was published last, and only while no newer request waits.
		if job.SentEpoch == nil || job.SentRevision == nil || job.SentEpoch.String() != ack.BindingEpoch ||
			*job.SentRevision != ack.Revision || job.SentGeneration == nil || *job.SentGeneration != job.Generation {
			return nil
		}
		if job.SentFaceID == nil || *job.SentFaceID != ack.SubDeviceID {
			return invalid("sub_device_id is not the face the command was sent for")
		}
		if job.AckStatus != nil {
			if *job.AckStatus != ack.Status {
				return invalid("the same command was acknowledged as %s before", *job.AckStatus)
			}
			out.Result = AckResultDuplicate
			return nil
		}
		if job.Status != DeliveryWaiting && job.Status != DeliverySending && job.Status != DeliveryPending {
			return nil
		}
		record := db.RecordDisplayAckParams{DeviceID: dev.ID, Status: DeliverySucceeded, AckStatus: &ack.Status, Now: now}
		out.Result = AckResultSucceeded
		if ack.Status == AckFailed {
			record.Status, out.Result = DeliveryFailed, AckResultFailed
			record.LastError = text("the monitor could not write to the face: " + ack.ErrorCode)
		}
		return q.RecordDisplayAck(ctx, record)
	})
	var bad *InvalidError
	if err != nil && !errors.As(err, &bad) {
		return out, fmt.Errorf("record the display acknowledgement of %s: %w", ack.DeviceID, err)
	}
	return out, err
}

func text(s string) *string { return &s }

// bounded keeps an error text short enough to store.
func bounded(s string) string {
	if len(s) > 300 {
		return s[:300]
	}
	return s
}
