// Package notify delivers transactional messages (sign-in codes) by e-mail or SMS.
package notify

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Channels.
const (
	ChannelEmail = "email"
	ChannelSMS   = "sms"
)

// Message is one outgoing message.
type Message struct {
	Channel string // ChannelEmail or ChannelSMS
	To      string // address or E.164 number
	Subject string // e-mail only
	Body    string
	// Code is the sign-in code inside Body, kept separately so developer tools and tests
	// can read it without parsing text. It is never logged by production drivers.
	Code string
}

// Notifier sends a message or reports why it could not.
type Notifier interface {
	Send(ctx context.Context, m Message) error
}

// Router sends each message through the driver of its channel.
type Router struct {
	Email Notifier
	SMS   Notifier
}

// Send implements Notifier.
func (r Router) Send(ctx context.Context, m Message) error {
	switch m.Channel {
	case ChannelEmail:
		if r.Email == nil {
			return fmt.Errorf("notify: no e-mail driver configured")
		}
		return r.Email.Send(ctx, m)
	case ChannelSMS:
		if r.SMS == nil {
			return fmt.Errorf("notify: no SMS driver configured")
		}
		return r.SMS.Send(ctx, m)
	default:
		return fmt.Errorf("notify: unknown channel %q", m.Channel)
	}
}

// Log is the driver for local work and tests: it writes the message to the log instead of
// sending it. The configuration refuses it in production, because a user would then never
// receive a code while the code sits in the logs.
type Log struct {
	Logger *slog.Logger
}

// Send implements Notifier.
func (l Log) Send(_ context.Context, m Message) error {
	l.Logger.Info("message not sent (log driver)", "channel", m.Channel, "to", m.To, "subject", m.Subject, "code", m.Code)
	return nil
}

// Recorder remembers the most recent messages per recipient and then passes them on.
// Developer tools and tests read sign-in codes from it.
type Recorder struct {
	Next Notifier // may be nil: record only

	mu   sync.Mutex
	sent []Recorded
}

// Recorded is a message with the wall-clock time it was sent.
type Recorded struct {
	Message
	At time.Time
}

const recorderCapacity = 200

// Send implements Notifier.
func (r *Recorder) Send(ctx context.Context, m Message) error {
	r.mu.Lock()
	r.sent = append(r.sent, Recorded{Message: m, At: time.Now().UTC()})
	if len(r.sent) > recorderCapacity {
		r.sent = r.sent[len(r.sent)-recorderCapacity:]
	}
	r.mu.Unlock()
	if r.Next == nil {
		return nil
	}
	return r.Next.Send(ctx, m)
}

// Last returns the newest message sent to the recipient.
func (r *Recorder) Last(to string) (Recorded, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.sent) - 1; i >= 0; i-- {
		if r.sent[i].To == to {
			return r.sent[i], true
		}
	}
	return Recorded{}, false
}

// All returns the recorded messages, newest first, optionally for one recipient.
func (r *Recorder) All(to string) []Recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Recorded, 0, len(r.sent))
	for i := len(r.sent) - 1; i >= 0; i-- {
		if to == "" || r.sent[i].To == to {
			out = append(out, r.sent[i])
		}
	}
	return out
}

// Count returns how many messages were recorded for the recipient.
func (r *Recorder) Count(to string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, m := range r.sent {
		if m.To == to {
			n++
		}
	}
	return n
}

// Failing is a driver that always fails; tests use it to exercise delivery errors.
type Failing struct{ Err error }

// Send implements Notifier.
func (f Failing) Send(context.Context, Message) error { return f.Err }
