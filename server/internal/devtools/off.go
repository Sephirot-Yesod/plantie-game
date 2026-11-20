//go:build !devtools

// Package devtools holds the developer endpoints behind /dev/v1. This file is what a
// release build contains: no endpoints, the real clock, nothing recorded. The tools
// themselves live in files built only with `-tags devtools`.
package devtools

import (
	"context"
	"log/slog"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/scheduler"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
)

// Compiled reports whether this binary contains the developer tools.
const Compiled = false

// Tools is always nil in this build.
type Tools struct{}

// Setup never enables anything in a build without the devtools tag.
func Setup(_ context.Context, cfg *config.Config, _ *pg.DB, log *slog.Logger) (*Tools, error) {
	if cfg.DevToolsEnabled {
		log.Warn("DEV_TOOLS_ENABLED is set, but this binary was built without `-tags devtools`: developer tools stay off")
	}
	return nil, nil
}

// Clock returns the real clock.
func (*Tools) Clock() clock.Clock { return clock.System{} }

// Link returns nothing: a release build has no stand-in for AWS IoT.
func (*Tools) Link() display.Link { return nil }

// WrapNotifier returns the notifier unchanged.
func (*Tools) WrapNotifier(n notify.Notifier) notify.Notifier { return n }

// Mount does nothing.
func (*Tools) Mount(*server.App, *scheduler.Runner) {}
