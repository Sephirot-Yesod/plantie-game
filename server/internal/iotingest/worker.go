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

// Handler deals with the body of one queue message. done says whether the message is
// finished with; attrs describe the outcome for the log. An error for which IsInvalid
// holds means the message never will be accepted, any other error a fault on this side.
type Handler func(ctx context.Context, body []byte) (done bool, attrs []any, err error)

// Worker moves messages from a queue that an IoT rule fills to their handler: readings
// (Service.Handler) or display acknowledgements (AckHandler).
type Worker struct {
	Name       string // what the messages are, for the log
	Queue      Queue
	Handler    Handler
	Log        *slog.Logger
	ErrorSleep time.Duration // pause after the queue could not be read
}

// Run reads the queue until ctx ends.
func (w *Worker) Run(ctx context.Context) {
	if w.Name == "" {
		w.Name = "device message"
	}
	w.Log.Info(w.Name + " worker started")
	for ctx.Err() == nil {
		messages, err := w.Queue.Receive(ctx)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			w.Log.Error("reading the "+w.Name+" queue failed", "err", err)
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
	w.Log.Info(w.Name + " worker stopped")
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
	name := w.Name
	if name == "" {
		name = "device message"
	}
	done, attrs, err := w.Handler(ctx, []byte(m.Body))
	attrs = append([]any{"message_id", m.ID}, attrs...)
	switch {
	case IsInvalid(err):
		// The reason names fields, never their values.
		w.Log.Warn(name+" refused", "message_id", m.ID, "reason", err.Error())
		return
	case err != nil:
		w.Log.Error(name+" failed; it will be tried again", append(attrs, "err", err)...)
		return
	case !done:
		w.Log.Debug(name+" kept for a retry", attrs...)
		return
	}
	if err := w.Queue.Delete(ctx, m); err != nil {
		// It will be delivered again; handling a message twice changes nothing.
		w.Log.Error("removing a handled "+name+" failed", "message_id", m.ID, "err", err)
		return
	}
	w.Log.Debug(name+" handled", attrs...)
}
