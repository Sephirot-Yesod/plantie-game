package iotsim

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
)

func TestTwoProcessesShareOneCloud(t *testing.T) {
	ctx := context.Background()
	// Two processes of one server: each has its own Cloud, both on the same documents.
	store := &memory{docs: map[string][]byte{}}
	one, two := NewWithStore(store), NewWithStore(store)
	const topic = "plantie-test/display/Plantiemoji-000042"

	if err := one.Publish(ctx, topic, []byte(`{"emoji":"thirsty","revision":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := two.Publish(ctx, topic, []byte(`{"emoji":"happy","revision":2}`)); err != nil {
		t.Fatal(err)
	}
	if err := one.Publish(ctx, "plantie-test/display/Plantiemoji-000043", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	// The monitor asks either of them and gets everything on its own topic, in order.
	for name, cloud := range map[string]*Cloud{"one": one, "two": two} {
		got, err := cloud.Published(ctx, topic, 0)
		if err != nil || len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 || string(got[1].Payload) != `{"emoji":"happy","revision":2}` {
			t.Fatalf("asked %s: %+v, %v", name, got, err)
		}
		if newer, _ := cloud.Published(ctx, topic, 1); len(newer) != 1 || newer[0].Seq != 2 {
			t.Errorf("asked %s for what is newer than 1: %+v", name, newer)
		}
	}
	if got, _ := one.Published(ctx, "plantie-test/display/nobody", 0); len(got) != 0 {
		t.Errorf("a topic nobody published on: %+v", got)
	}
	if err := one.Publish(ctx, topic, []byte(`not json`)); err == nil {
		t.Error("a payload that is not JSON was taken")
	}
	// Only the newest messages of a topic are kept.
	for i := 0; i < keep+5; i++ {
		_ = two.Publish(ctx, topic, []byte(`{}`))
	}
	if got, _ := one.Published(ctx, topic, 0); len(got) != keep || got[len(got)-1].Seq != keep+7 {
		t.Errorf("after many messages: %d kept, last seq %d", len(got), got[len(got)-1].Seq)
	}
}

func TestShadowsMergeAndCheckTheVersion(t *testing.T) {
	ctx := context.Background()
	store := &memory{docs: map[string][]byte{}}
	server, monitor := NewWithStore(store), NewWithStore(store)
	const thing, name = "Plantiemoji-000042", "plantie-test-display"

	if _, err := server.Shadow(ctx, thing, name); !errors.Is(err, display.ErrNoShadow) {
		t.Fatalf("a shadow that does not exist: %v", err)
	}
	if err := server.UpdateShadow(ctx, thing, name, json.RawMessage(`{"reported":{"bootstrap":true}}`), 0); err != nil {
		t.Fatal(err)
	}
	doc, err := server.Shadow(ctx, thing, name)
	if err != nil || doc.Version != 1 || doc.Reported["bootstrap"] != true || len(doc.Desired) != 0 {
		t.Fatalf("after creating: %+v, %v", doc, err)
	}
	// Written against the version that was read; a second writer with the same version loses.
	desired := json.RawMessage(`{"desired":{"display":{"revision":1,"emoji":"thirsty","status":"ready"}}}`)
	if err := server.UpdateShadow(ctx, thing, name, desired, 1); err != nil {
		t.Fatal(err)
	}
	if err := server.UpdateShadow(ctx, thing, name, desired, 1); !errors.Is(err, display.ErrShadowConflict) {
		t.Errorf("an update against an old version: %v", err)
	}
	// The monitor, another process, answers. What is written merges into what is there,
	// and null removes a key.
	if err := monitor.Report(ctx, thing, name, map[string]any{"display": map[string]any{"revision": 1, "emoji": "thirsty"}}); err != nil {
		t.Fatal(err)
	}
	if err := server.UpdateShadow(ctx, thing, name, json.RawMessage(`{"desired":{"display":{"revision":2,"emoji":null,"status":"inactive"}}}`), 0); err != nil {
		t.Fatal(err)
	}
	doc, _ = monitor.Shadow(ctx, thing, name)
	wanted, _ := doc.Desired["display"].(map[string]any)
	echoed, _ := doc.Reported["display"].(map[string]any)
	if doc.Version != 4 || wanted["revision"] != 2.0 || wanted["status"] != "inactive" || echoed["emoji"] != "thirsty" || doc.Reported["bootstrap"] != true {
		t.Errorf("after merging: %+v", doc)
	}
	if _, has := wanted["emoji"]; has {
		t.Errorf("null did not remove the key: %v", wanted)
	}

	// Failures a test can switch on, and a clean slate.
	server.FailShadows(errors.New("simulated: timeout"))
	if _, err := server.Shadow(ctx, thing, name); err == nil {
		t.Error("a failing cloud answered")
	}
	server.FailPublishes(1)
	if err := server.Publish(ctx, "t", []byte(`{}`)); err == nil {
		t.Error("a failing broker took the message")
	}
	if err := server.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := monitor.Shadow(ctx, thing, name); !errors.Is(err, display.ErrNoShadow) {
		t.Errorf("after a reset: %v", err)
	}
}
