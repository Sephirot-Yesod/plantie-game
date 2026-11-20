// Package iotsim is a stand-in for the data endpoint of AWS IoT Core that lives in memory:
// it remembers the messages published to it and keeps named shadows with the merge and
// version rules of the real thing. The tests use it, and so do the developer tools, where
// the web simulator plays the monitor on the other side.
package iotsim

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
)

// Message is one published message.
type Message struct {
	Seq     int             `json:"seq"` // counts up from 1 across all topics
	Topic   string          `json:"topic"`
	Payload json.RawMessage `json:"payload"`
	At      time.Time       `json:"at"`
}

type shadow struct {
	version  int64
	desired  map[string]any
	reported map[string]any
}

// Cloud implements display.Link.
type Cloud struct {
	mu        sync.Mutex
	seq       int
	messages  []Message
	shadows   map[string]*shadow
	failures  int   // publishes that are still to fail
	shadowErr error // returned by every shadow call while set
}

var _ display.Link = (*Cloud)(nil)

// keep is how many published messages are remembered.
const keep = 500

// New returns an empty cloud.
func New() *Cloud { return &Cloud{shadows: map[string]*shadow{}} }

// Reset forgets everything.
func (c *Cloud) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq, c.messages, c.shadows, c.failures, c.shadowErr = 0, nil, map[string]*shadow{}, 0, nil
}

// FailPublishes makes the next n publishes fail, as an unreachable broker would.
func (c *Cloud) FailPublishes(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failures = n
}

// FailShadows makes every shadow call fail with err until it is called with nil.
func (c *Cloud) FailShadows(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.shadowErr = err
}

// Publish implements display.Link.
func (c *Cloud) Publish(_ context.Context, topic string, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failures > 0 {
		c.failures--
		return errors.New("simulated: the broker cannot be reached")
	}
	if !json.Valid(payload) {
		return errors.New("simulated: the payload is not JSON")
	}
	c.seq++
	c.messages = append(c.messages, Message{Seq: c.seq, Topic: topic, Payload: append(json.RawMessage(nil), payload...), At: time.Now().UTC()})
	if len(c.messages) > keep {
		c.messages = c.messages[len(c.messages)-keep:]
	}
	return nil
}

// Published returns the messages on a topic with a sequence number above after, oldest
// first. This is the monitor's side: what it would have received while connected.
func (c *Cloud) Published(topic string, after int) []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []Message{}
	for _, m := range c.messages {
		if m.Topic == topic && m.Seq > after {
			out = append(out, m)
		}
	}
	return out
}

func key(thing, name string) string { return thing + "\x00" + name }

// Shadow implements display.Link.
func (c *Cloud) Shadow(_ context.Context, thing, name string) (display.ShadowDocument, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shadowErr != nil {
		return display.ShadowDocument{}, c.shadowErr
	}
	s, ok := c.shadows[key(thing, name)]
	if !ok {
		return display.ShadowDocument{}, display.ErrNoShadow
	}
	return display.ShadowDocument{Version: s.version, Desired: clone(s.desired), Reported: clone(s.reported)}, nil
}

// UpdateShadow implements display.Link.
func (c *Cloud) UpdateShadow(_ context.Context, thing, name string, state json.RawMessage, version int64) error {
	var update struct {
		Desired  map[string]any `json:"desired"`
		Reported map[string]any `json:"reported"`
	}
	if err := json.Unmarshal(state, &update); err != nil {
		return errors.New("simulated: the state is not a JSON object")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.shadowErr != nil {
		return c.shadowErr
	}
	s, ok := c.shadows[key(thing, name)]
	if !ok {
		s = &shadow{desired: map[string]any{}, reported: map[string]any{}}
		c.shadows[key(thing, name)] = s
	}
	if version != 0 && version != s.version {
		return display.ErrShadowConflict
	}
	merge(s.desired, update.Desired)
	merge(s.reported, update.Reported)
	s.version++
	return nil
}

// Report is the monitor writing to the reported part of its shadow.
func (c *Cloud) Report(thing, name string, reported map[string]any) error {
	raw, err := json.Marshal(map[string]any{"reported": reported})
	if err != nil {
		return err
	}
	return c.UpdateShadow(context.Background(), thing, name, raw, 0)
}

// merge applies a shadow update: objects are merged key by key, null removes a key, and
// anything else replaces what was there.
func merge(into, from map[string]any) {
	for k, v := range from {
		switch value := v.(type) {
		case nil:
			delete(into, k)
		case map[string]any:
			child, ok := into[k].(map[string]any)
			if !ok {
				child = map[string]any{}
				into[k] = child
			}
			merge(child, value)
		default:
			into[k] = v
		}
	}
}

// clone copies a document through JSON, which is also how the real cloud hands it out.
func clone(doc map[string]any) map[string]any {
	raw, _ := json.Marshal(doc)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return out
}
