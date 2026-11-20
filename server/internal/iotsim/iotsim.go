// Package iotsim is a stand-in for the data endpoint of AWS IoT Core: it remembers the
// messages published to it and keeps named shadows with the merge and version rules of the
// real thing. The tests use it, and so do the developer tools, where the web simulator
// plays the monitor on the other side.
//
// What it remembers lives in a Store. In tests that is the memory of the process. The
// developer tools keep it in the database instead, because a hosted server may run as
// several processes (if only for a moment during a release), and a message "published" in
// one must be there for the monitor that asks another.
package iotsim

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
)

// Store keeps the cloud's documents: one per topic, one per shadow.
type Store interface {
	// View returns the document under key, or nil when there is none.
	View(ctx context.Context, key string) ([]byte, error)
	// Update reads the document under key (nil when there is none), lets change replace it,
	// and writes the result, as one step that nobody else can get in between. When change
	// fails nothing is written.
	Update(ctx context.Context, key string, change func(doc []byte) ([]byte, error)) error
	// Clear removes every document.
	Clear(ctx context.Context) error
}

// Message is one published message.
type Message struct {
	Seq     int             `json:"seq"` // counts up from 1 within its topic
	Topic   string          `json:"topic"`
	Payload json.RawMessage `json:"payload"`
	At      time.Time       `json:"at"`
}

// topic is the document of one topic: its newest messages.
type topic struct {
	Seq      int       `json:"seq"`
	Messages []Message `json:"messages"`
}

// shadow is the document of one named shadow.
type shadow struct {
	Version  int64          `json:"version"`
	Desired  map[string]any `json:"desired"`
	Reported map[string]any `json:"reported"`
}

// Cloud implements display.Link.
type Cloud struct {
	store Store

	mu        sync.Mutex
	failures  int   // publishes that are still to fail
	shadowErr error // returned by every shadow call while set
}

var _ display.Link = (*Cloud)(nil)

// keep is how many messages are remembered per topic.
const keep = 50

// New returns an empty cloud that lives in the memory of this process.
func New() *Cloud { return NewWithStore(&memory{docs: map[string][]byte{}}) }

// NewWithStore returns a cloud on top of documents kept elsewhere.
func NewWithStore(store Store) *Cloud { return &Cloud{store: store} }

// Reset forgets everything.
func (c *Cloud) Reset(ctx context.Context) error {
	c.mu.Lock()
	c.failures, c.shadowErr = 0, nil
	c.mu.Unlock()
	return c.store.Clear(ctx)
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

func topicKey(name string) string         { return "topic/" + name }
func shadowKey(thing, name string) string { return "shadow/" + thing + "/" + name }

// Publish implements display.Link.
func (c *Cloud) Publish(ctx context.Context, name string, payload []byte) error {
	c.mu.Lock()
	failing := c.failures > 0
	if failing {
		c.failures--
	}
	c.mu.Unlock()
	if failing {
		return errors.New("simulated: the broker cannot be reached")
	}
	if !json.Valid(payload) {
		return errors.New("simulated: the payload is not JSON")
	}
	return c.store.Update(ctx, topicKey(name), func(doc []byte) ([]byte, error) {
		var t topic
		if len(doc) > 0 {
			if err := json.Unmarshal(doc, &t); err != nil {
				return nil, err
			}
		}
		t.Seq++
		t.Messages = append(t.Messages, Message{Seq: t.Seq, Topic: name, Payload: append(json.RawMessage(nil), payload...), At: time.Now().UTC()})
		if len(t.Messages) > keep {
			t.Messages = t.Messages[len(t.Messages)-keep:]
		}
		return json.Marshal(t)
	})
}

// Published returns the messages on a topic with a sequence number above after, oldest
// first. This is the monitor's side: what it would have received while connected.
func (c *Cloud) Published(ctx context.Context, name string, after int) ([]Message, error) {
	doc, err := c.store.View(ctx, topicKey(name))
	if err != nil {
		return nil, err
	}
	out := []Message{}
	if len(doc) == 0 {
		return out, nil
	}
	var t topic
	if err := json.Unmarshal(doc, &t); err != nil {
		return nil, err
	}
	for _, m := range t.Messages {
		if m.Seq > after {
			out = append(out, m)
		}
	}
	return out, nil
}

func (c *Cloud) shadowFailure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.shadowErr
}

// Shadow implements display.Link.
func (c *Cloud) Shadow(ctx context.Context, thing, name string) (display.ShadowDocument, error) {
	if err := c.shadowFailure(); err != nil {
		return display.ShadowDocument{}, err
	}
	doc, err := c.store.View(ctx, shadowKey(thing, name))
	if err != nil {
		return display.ShadowDocument{}, err
	}
	if len(doc) == 0 {
		return display.ShadowDocument{}, display.ErrNoShadow
	}
	var s shadow
	if err := json.Unmarshal(doc, &s); err != nil {
		return display.ShadowDocument{}, err
	}
	return display.ShadowDocument{Version: s.Version, Desired: orEmpty(s.Desired), Reported: orEmpty(s.Reported)}, nil
}

// UpdateShadow implements display.Link.
func (c *Cloud) UpdateShadow(ctx context.Context, thing, name string, state json.RawMessage, version int64) error {
	var update struct {
		Desired  map[string]any `json:"desired"`
		Reported map[string]any `json:"reported"`
	}
	if err := json.Unmarshal(state, &update); err != nil {
		return errors.New("simulated: the state is not a JSON object")
	}
	if err := c.shadowFailure(); err != nil {
		return err
	}
	return c.store.Update(ctx, shadowKey(thing, name), func(doc []byte) ([]byte, error) {
		s := shadow{}
		if len(doc) > 0 {
			if err := json.Unmarshal(doc, &s); err != nil {
				return nil, err
			}
		}
		if version != 0 && version != s.Version {
			return nil, display.ErrShadowConflict
		}
		s.Desired, s.Reported = orEmpty(s.Desired), orEmpty(s.Reported)
		merge(s.Desired, update.Desired)
		merge(s.Reported, update.Reported)
		s.Version++
		return json.Marshal(s)
	})
}

// Report is the monitor writing to the reported part of its shadow.
func (c *Cloud) Report(ctx context.Context, thing, name string, reported map[string]any) error {
	raw, err := json.Marshal(map[string]any{"reported": reported})
	if err != nil {
		return err
	}
	return c.UpdateShadow(ctx, thing, name, raw, 0)
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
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

// memory is a Store in the memory of this process.
type memory struct {
	mu   sync.Mutex
	docs map[string][]byte
}

func (m *memory) View(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.docs[key]...), nil
}

func (m *memory) Update(_ context.Context, key string, change func(doc []byte) ([]byte, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next, err := change(append([]byte(nil), m.docs[key]...))
	if err != nil {
		return err
	}
	m.docs[key] = next
	return nil
}

func (m *memory) Clear(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.docs = map[string][]byte{}
	return nil
}
