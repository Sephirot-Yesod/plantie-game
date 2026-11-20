//go:build devtools

package devtools

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/iotsim"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

// A hosted server may run as several processes. What the developer tools remember must be
// the same in all of them; these tests give two "processes" one database.

func newClock(database *pg.DB) *sharedClock {
	return &sharedClock{Offset: clock.NewOffset(0), store: shared{db: database}}
}

func TestSharedDocumentsAreChangedOneAtATime(t *testing.T) {
	database := testkit.DB(t)
	ctx := context.Background()
	store := shared{db: database, prefix: "dev.test."}

	if doc, err := store.View(ctx, "counter"); err != nil || doc != nil {
		t.Fatalf("a document that does not exist: %q, %v", doc, err)
	}
	// Twenty writers add one each: none may overwrite what another just wrote.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := store.Update(ctx, "counter", func(doc []byte) ([]byte, error) {
				var n int
				if len(doc) > 0 {
					_ = json.Unmarshal(doc, &n)
				}
				return json.Marshal(n + 1)
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if doc, _ := store.View(ctx, "counter"); string(doc) != "20" {
		t.Errorf("after twenty increments: %s", doc)
	}
	// A change that fails writes nothing.
	failed := store.Update(ctx, "counter", func([]byte) ([]byte, error) { return nil, context.Canceled })
	if doc, _ := store.View(ctx, "counter"); failed == nil || string(doc) != "20" {
		t.Errorf("after a failed change: %s, %v", doc, failed)
	}
	// Clearing takes this set's documents and nobody else's.
	other := shared{db: database, prefix: "other."}
	_ = other.Update(ctx, "kept", func([]byte) ([]byte, error) { return []byte(`true`), nil })
	if err := store.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	gone, _ := store.View(ctx, "counter")
	kept, _ := other.View(ctx, "kept")
	if gone != nil || string(kept) != "true" {
		t.Errorf("after clearing: own %q, other %q", gone, kept)
	}
}

func TestSignInCodesSentByOneProcessAreReadableInAnother(t *testing.T) {
	database := testkit.DB(t)
	ctx := context.Background()
	passedOn := &notify.Recorder{}
	one := &outbox{store: shared{db: database}, next: passedOn}
	two := &outbox{store: shared{db: database}}

	if err := one.Send(ctx, notify.Message{Channel: notify.ChannelEmail, To: "ada@example.test", Subject: "Your code", Code: "123456"}); err != nil {
		t.Fatal(err)
	}
	if err := two.Send(ctx, notify.Message{Channel: notify.ChannelEmail, To: "bob@example.test", Code: "654321"}); err != nil {
		t.Fatal(err)
	}
	if err := one.Send(ctx, notify.Message{Channel: notify.ChannelEmail, To: "ada@example.test", Code: "111111"}); err != nil {
		t.Fatal(err)
	}
	forAda, err := two.all(ctx, "ada@example.test")
	if err != nil || len(forAda) != 2 || forAda[0].Code != "111111" || forAda[1].Code != "123456" || forAda[0].At.IsZero() {
		t.Fatalf("Ada's messages, newest first: %+v, %v", forAda, err)
	}
	if everything, _ := one.all(ctx, ""); len(everything) != 3 {
		t.Errorf("all messages: %+v", everything)
	}
	// The real driver still gets every message of the process that has one.
	if passedOn.Count("ada@example.test") != 2 {
		t.Errorf("passed on to the driver: %d", passedOn.Count("ada@example.test"))
	}
}

func TestTheClockMovesForEveryProcess(t *testing.T) {
	database := testkit.DB(t)
	ctx := context.Background()
	one, two := newClock(database), newClock(database)

	if err := one.change(ctx, func(s int64) int64 { return s + 3600 }); err != nil {
		t.Fatal(err)
	}
	if one.Get() != time.Hour {
		t.Fatalf("the process that moved it: %s", one.Get())
	}
	// The other process finds out the next time it looks, which is before a request.
	two.sync(ctx)
	if two.Get() != time.Hour {
		t.Fatalf("the other process: %s", two.Get())
	}
	// It does not ask the database on every request.
	_ = one.change(ctx, func(s int64) int64 { return s + 60 })
	two.sync(ctx)
	if two.Get() != time.Hour {
		t.Errorf("looked again within the second: %s", two.Get())
	}
	two.synced = time.Time{}
	two.sync(ctx)
	if two.Get() != time.Hour+time.Minute {
		t.Errorf("after the second was over: %s", two.Get())
	}
	// Both move it at once, each still believing an old value: the moves add up, the clock
	// never goes back.
	stale := newClock(database) // believes the offset is zero
	var wg sync.WaitGroup
	for _, c := range []*sharedClock{one, stale} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.change(ctx, func(s int64) int64 { return s + 86400 }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	fresh := newClock(database)
	if err := fresh.load(ctx); err != nil || fresh.Get() != 48*time.Hour+time.Hour+time.Minute {
		t.Errorf("after two moves at once: %s, %v", fresh.Get(), err)
	}
}

func TestTheStandInForAWSIoTIsSharedToo(t *testing.T) {
	database := testkit.DB(t)
	ctx := context.Background()
	one := iotsim.NewWithStore(shared{db: database, prefix: prefixCloud})
	two := iotsim.NewWithStore(shared{db: database, prefix: prefixCloud})
	const topic = "plantemoji-dev/display/PEM0000000001"

	// The process whose sender published is not the one the monitor asks.
	if err := one.Publish(ctx, topic, []byte(`{"emoji":"thirsty","revision":1}`)); err != nil {
		t.Fatal(err)
	}
	got, err := two.Published(ctx, topic, 0)
	if err != nil || len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("asked the other process: %+v, %v", got, err)
	}
	var payload map[string]any
	if err := json.Unmarshal(got[0].Payload, &payload); err != nil || payload["emoji"] != "thirsty" {
		t.Errorf("payload = %s", got[0].Payload)
	}
	if err := one.UpdateShadow(ctx, "PEM0000000001", "plantemoji-dev-display", json.RawMessage(`{"desired":{"display":{"revision":1}}}`), 0); err != nil {
		t.Fatal(err)
	}
	if err := two.Report(ctx, "PEM0000000001", "plantemoji-dev-display", map[string]any{"apply_result": map[string]any{"revision": 1, "status": "written"}}); err != nil {
		t.Fatal(err)
	}
	doc, err := one.Shadow(ctx, "PEM0000000001", "plantemoji-dev-display")
	result, _ := doc.Reported["apply_result"].(map[string]any)
	if err != nil || doc.Version != 2 || result["status"] != "written" {
		t.Errorf("the shadow as the first process sees it: %+v, %v", doc, err)
	}
	// A reset in one process empties it for both, and leaves other settings alone.
	clk := newClock(database)
	_ = clk.change(ctx, func(int64) int64 { return 60 })
	if err := two.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if left, _ := one.Published(ctx, topic, 0); len(left) != 0 {
		t.Errorf("after the reset: %+v", left)
	}
	if err := clk.load(ctx); err != nil || clk.Get() != time.Minute {
		t.Errorf("the reset of the stand-in touched the clock: %s, %v", clk.Get(), err)
	}
}
