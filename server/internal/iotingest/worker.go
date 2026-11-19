package iotingest

import (
	"context"
	"log/slog"
	"time"
)

// Queue is what the worker needs from the message queue that the IoT rule fills.
type Queue interface {
	// Receive waits for messages and returns the ones that arrived, possibly none.
	Receive(ctx context.Context) ([]QueueMessage, error)
	// Delete removes a message that has been dealt with. A message that is not deleted
	// comes back after the queue's visibility timeout.
	Delete(ctx context.Context, m QueueMessage) error
}

// QueueMessage is one message as the queue hands it out.
type QueueMessage struct {
	ID      string
	Body    string
	Receipt string
}

// Worker moves device messages from the queue into the ingest service.
type Worker struct {
	Queue      Queue
	Service    *Service
	Log        *slog.Logger
	ErrorSleep time.Duration // pause after the queue could not be read
}

// Run reads the queue until ctx ends.
func (w *Worker) Run(ctx context.Context) {
	w.Log.Info("device message worker started")
	for ctx.Err() == nil {
		messages, err := w.Queue.Receive(ctx)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			w.Log.Error("reading the device message queue failed", "err", err)
			select {
			case <-ctx.Done():
			case <-time.After(w.ErrorSleep):
			}
			continue
		}
		for _, m := range messages {
			w.Handle(ctx, m)
		}
	}
	w.Log.Info("device message worker stopped")
}

// Handle deals with one message and decides whether it leaves the queue:
//
//   - stored, duplicate, nothing to store, no owner and too old: deleted;
//   - no owner yet but fresh: left, so that it comes back in a few minutes, when the owner
//     who is binding the device now may exist;
//   - not a valid message: left to the queue's dead-letter policy (as plantie does), where
//     someone can look at what the firmware sent;
//   - a fault on this side: left, to be tried again.
func (w *Worker) Handle(ctx context.Context, m QueueMessage) {
	out, err := w.Service.Handle(ctx, []byte(m.Body))
	switch {
	case IsInvalid(err):
		// The reason names fields, never their values.
		w.Log.Warn("device message refused", "message_id", m.ID, "reason", err.Error())
		return
	case err != nil:
		w.Log.Error("device message failed; it will be tried again", "message_id", m.ID, "device", out.DeviceID, "err", err)
		return
	case !out.Done():
		w.Log.Debug("device message kept for a retry", "message_id", m.ID, "device", out.DeviceID, "result", out.Result)
		return
	}
	if err := w.Queue.Delete(ctx, m); err != nil {
		// It will be delivered again; readings are stored once whatever happens.
		w.Log.Error("removing a handled device message failed", "message_id", m.ID, "err", err)
		return
	}
	w.Log.Debug("device message handled", "message_id", m.ID, "device", out.DeviceID, "kind", out.Kind,
		"result", out.Result, "accepted", out.Accepted, "duplicates", out.Duplicates, "rejected", out.Rejected)
}
