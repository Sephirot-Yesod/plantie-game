package server_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/scheduler"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/testkit"
)

func TestSweepsAreRegisteredAndRunnable(t *testing.T) {
	app := testkit.NewApp(t)
	names := app.Runner.Names()
	want := []string{server.SweepCleanupAuth, server.SweepEnsurePartitions, server.SweepPurgeAccounts, server.SweepPurgePlants}
	if len(names) != len(want) {
		t.Fatalf("sweeps = %v", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("sweeps = %v, want %v", names, want)
		}
	}
	// Every sweep runs cleanly on an empty database, twice.
	for _, name := range names {
		app.Sweep(name)
		app.Sweep(name)
	}
	if _, err := app.Runner.RunOnce(context.Background(), "no_such_sweep"); err == nil {
		t.Error("an unknown sweep was accepted")
	}
}

// With several instances running the scheduler, a sweep must run on one of them at a time.
func TestASweepRunsOnOneInstanceAtATime(t *testing.T) {
	app := testkit.NewApp(t)
	started, release := make(chan struct{}), make(chan struct{})
	app.Runner.Register(scheduler.Sweep{
		Name: "slow", Every: time.Hour,
		Run: func(context.Context, time.Time) (string, error) {
			close(started)
			<-release
			return "done", nil
		},
	})
	// A second "instance": its own runner on the same database.
	second := scheduler.New(app.DB, app.Clock, app.Server.Deps.Log)
	second.Register(scheduler.Sweep{Name: "slow", Every: time.Hour, Run: func(context.Context, time.Time) (string, error) {
		t.Error("the sweep ran on a second instance while the first one held it")
		return "", nil
	}})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if summary, err := app.Runner.RunOnce(context.Background(), "slow"); err != nil || summary != "done" {
			t.Errorf("first instance: %q, %v", summary, err)
		}
	}()
	<-started
	if _, err := second.RunOnce(context.Background(), "slow"); err != scheduler.ErrBusy {
		t.Errorf("second instance: %v, want ErrBusy", err)
	}
	close(release)
	wg.Wait()

	// Once the first run is over the lock is free again.
	third := scheduler.New(app.DB, app.Clock, app.Server.Deps.Log)
	third.Register(scheduler.Sweep{Name: "slow", Every: time.Hour, Run: func(context.Context, time.Time) (string, error) { return "again", nil }})
	if summary, err := third.RunOnce(context.Background(), "slow"); err != nil || summary != "again" {
		t.Errorf("after release: %q, %v", summary, err)
	}
}

func TestCleanupSweepRemovesOnlyOldRows(t *testing.T) {
	app := testkit.NewApp(t)
	c := app.Client()
	c.SignIn("")
	old := app.Client()
	old.SignIn("")
	old.Do("POST", "/auth/logout", nil).OK(204)

	app.Clock.Advance(29 * 24 * time.Hour)
	app.Sweep(server.SweepCleanupAuth)
	if n := app.Count(`SELECT count(*) FROM sessions`); n != 2 {
		t.Errorf("%d sessions after 29 days, want 2 (nothing is old enough yet)", n)
	}
	if n := app.Count(`SELECT count(*) FROM auth_otps`); n != 0 {
		t.Errorf("%d spent sign-in codes left after 29 days", n)
	}

	// The signed-out session is removed 30 days after it ended; the live one stays usable.
	app.Clock.Advance(2 * 24 * time.Hour)
	c.Refresh()
	app.Sweep(server.SweepCleanupAuth)
	if n := app.Count(`SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("%d sessions after 31 days, want 1", n)
	}
	c.Do("GET", "/me", nil).OK(200)
}
