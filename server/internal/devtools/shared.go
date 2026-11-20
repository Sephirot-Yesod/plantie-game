//go:build devtools

package devtools

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// What the developer tools remember (the clock offset, the "sent" sign-in codes, the
// stand-in for AWS IoT) is kept in the settings table and not in the memory of the
// process. A hosted server may run as several processes, if only for a moment during a
// release: a sign-in code "sent" by one must be readable from another, a clock moved in
// one must have moved in all, and a display message published by one must be there for the
// monitor that asks another.

// Keys in the settings table.
const (
	settingClockOffset = "dev.clock_offset_seconds"
	settingOutbox      = "dev.outbox"
	prefixCloud        = "dev.iot."
)

// shared is a set of JSON documents in the settings table, each under prefix + key.
// It implements iotsim.Store.
type shared struct {
	db     *pg.DB
	prefix string
}

// View returns the document under key, or nil when there is none.
func (s shared) View(ctx context.Context, key string) ([]byte, error) {
	raw, err := s.db.Q().GetSetting(ctx, s.prefix+key)
	if pg.NoRows(err) || (err == nil && string(raw) == "null") {
		return nil, nil
	}
	return raw, err
}

// Update reads the document under key, lets change replace it and writes the result. The
// row is locked in between, so two processes cannot both change what the other has not
// seen. When change fails nothing is written.
func (s shared) Update(ctx context.Context, key string, change func(doc []byte) ([]byte, error)) error {
	key = s.prefix + key
	// The time of this row is real time: the clock the tools move is itself kept here.
	now := clock.System{}.Now()
	return s.db.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		if err := q.InsertSettingIfAbsent(ctx, db.InsertSettingIfAbsentParams{Key: key, Value: json.RawMessage("null"), Now: now}); err != nil {
			return err
		}
		raw, err := q.LockSetting(ctx, key)
		if err != nil {
			return err
		}
		var doc []byte
		if string(raw) != "null" {
			doc = raw
		}
		next, err := change(doc)
		if err != nil {
			return err
		}
		return q.PutSetting(ctx, db.PutSettingParams{Key: key, Value: next, Now: now})
	})
}

// Clear removes every document under the prefix.
func (s shared) Clear(ctx context.Context) error {
	return s.db.Q().DeleteSettingsByPrefix(ctx, s.prefix)
}

// outbox records what the server "sent" (sign-in codes) and passes it on to the real
// driver. GET /dev/v1/outbox reads it.
type outbox struct {
	store shared
	next  notify.Notifier
}

// outboxCapacity is how many messages are kept.
const outboxCapacity = 200

// Send implements notify.Notifier.
func (o *outbox) Send(ctx context.Context, m notify.Message) error {
	err := o.store.Update(ctx, settingOutbox, func(doc []byte) ([]byte, error) {
		var sent []notify.Recorded
		if len(doc) > 0 {
			if err := json.Unmarshal(doc, &sent); err != nil {
				return nil, err
			}
		}
		sent = append(sent, notify.Recorded{Message: m, At: time.Now().UTC()})
		if len(sent) > outboxCapacity {
			sent = sent[len(sent)-outboxCapacity:]
		}
		return json.Marshal(sent)
	})
	if err != nil {
		return err
	}
	if o.next == nil {
		return nil
	}
	return o.next.Send(ctx, m)
}

// all returns the recorded messages, newest first, optionally for one recipient.
func (o *outbox) all(ctx context.Context, to string) ([]notify.Recorded, error) {
	doc, err := o.store.View(ctx, settingOutbox)
	if err != nil || len(doc) == 0 {
		return nil, err
	}
	var sent []notify.Recorded
	if err := json.Unmarshal(doc, &sent); err != nil {
		return nil, err
	}
	out := make([]notify.Recorded, 0, len(sent))
	for i := len(sent) - 1; i >= 0; i-- {
		if to == "" || sent[i].To == to {
			out = append(out, sent[i])
		}
	}
	return out, nil
}

// sharedClock is the movable clock. The offset is in the settings table; every process
// looks it up again at most once a second, before it handles a request.
type sharedClock struct {
	*clock.Offset
	store shared

	mu     sync.Mutex
	synced time.Time
}

const clockSyncEvery = time.Second

// load reads the offset from the settings table into this process.
func (c *sharedClock) load(ctx context.Context) error {
	doc, err := c.store.View(ctx, settingClockOffset)
	if err != nil {
		return err
	}
	var seconds int64
	if len(doc) > 0 {
		_ = json.Unmarshal(doc, &seconds)
	}
	if seconds < 0 {
		seconds = 0
	}
	c.Set(time.Duration(seconds) * time.Second)
	return nil
}

// sync brings this process up to date if it has not looked for a while.
func (c *sharedClock) sync(ctx context.Context) {
	c.mu.Lock()
	due := time.Since(c.synced) >= clockSyncEvery
	if due {
		c.synced = time.Now()
	}
	c.mu.Unlock()
	if due {
		_ = c.load(ctx) // on a failure the offset this process knows stays in use
	}
}

// change sets the offset to what next makes of the stored one, for all processes.
func (c *sharedClock) change(ctx context.Context, next func(seconds int64) int64) error {
	var seconds int64
	err := c.store.Update(ctx, settingClockOffset, func(doc []byte) ([]byte, error) {
		var stored int64
		if len(doc) > 0 {
			_ = json.Unmarshal(doc, &stored)
		}
		seconds = next(stored)
		return json.Marshal(seconds)
	})
	if err != nil {
		return err
	}
	c.Set(time.Duration(seconds) * time.Second)
	c.mu.Lock()
	c.synced = time.Now()
	c.mu.Unlock()
	return nil
}
