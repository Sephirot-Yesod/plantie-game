// Package clock is the one source of business time.
//
// Every "is it due yet" decision (code expiry, quota month, offline detection,
// retention sweeps) reads a Clock and passes the value into SQL as a parameter;
// queries never call now(). That is what lets developer tools and tests move
// time. Wall time is still used where the outside world demands it (TLS,
// tokens for third-party services).
//
// All values are UTC and truncated to whole seconds, which is also the
// precision of the database columns and of timestamps on the wire.
package clock

import (
	"sync"
	"time"
)

// Clock returns the current business time (UTC, whole seconds).
type Clock interface {
	Now() time.Time
}

// System is the real clock.
type System struct{}

// Now implements Clock.
func (System) Now() time.Time { return time.Now().UTC().Truncate(time.Second) }

// Offset is the real clock shifted by an adjustable amount. Developer tools
// use it to make time-dependent behaviour testable in seconds.
type Offset struct {
	mu     sync.RWMutex
	offset time.Duration
}

// NewOffset returns a clock running offset ahead of the real one.
func NewOffset(offset time.Duration) *Offset { return &Offset{offset: offset} }

// Now implements Clock.
func (o *Offset) Now() time.Time {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return time.Now().Add(o.offset).UTC().Truncate(time.Second)
}

// Get returns the current shift.
func (o *Offset) Get() time.Duration {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.offset
}

// Set replaces the shift.
func (o *Offset) Set(d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.offset = d
}

// Fake is a manually driven clock for tests.
type Fake struct {
	mu sync.RWMutex
	t  time.Time
}

// NewFake returns a clock frozen at t.
func NewFake(t time.Time) *Fake { return &Fake{t: t.UTC().Truncate(time.Second)} }

// Now implements Clock.
func (f *Fake) Now() time.Time {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.t
}

// Advance moves the clock forward by d.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d).UTC().Truncate(time.Second)
}

// Set moves the clock to t.
func (f *Fake) Set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = t.UTC().Truncate(time.Second)
}
