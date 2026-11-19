package server

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/points"
)

// RetainedUserTables are tables with a user_id column that deliberately survive account
// deletion as they are. Everything else with such a column must be named by a purger; a
// test compares both lists with the live schema.
var RetainedUserTables = []string{}

// registerPurgers lists, per domain, what is erased when an account is finally deleted
// (stage two of deletion; see account.Service.PurgeDue). Order matters only where foreign
// keys do.
func (a *App) registerPurgers() {
	a.Account.RegisterPurger(account.Purger{
		Name:   "sessions and installs",
		Tables: []string{"sessions", "installations"},
		Purge: func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, _ time.Time) error {
			q := db.New(tx)
			if err := q.DeleteUserSessions(ctx, userID); err != nil {
				return err
			}
			return q.UnlinkUserInstallations(ctx, userID)
		},
	})
	a.Account.RegisterPurger(account.Purger{
		Name:   "membership",
		Tables: []string{"entitlements"},
		Purge: func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, _ time.Time) error {
			return db.New(tx).DeleteUserEntitlements(ctx, userID)
		},
	})
	a.Account.RegisterPurger(account.Purger{
		Name: "points",
		// reward_claims rows stay as anonymous "already used" guards.
		Tables: []string{"points_accounts", "points_lots", "points_ledger", "reward_claims"},
		Purge: func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, _ time.Time) error {
			return points.Purge(ctx, db.New(tx), userID)
		},
	})
	a.Account.RegisterPurger(account.Purger{
		Name:   "diagnoses and their allowance",
		Tables: []string{"diagnoses", "diagnosis_usage"},
		Purge: func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, _ time.Time) error {
			q := db.New(tx)
			if err := q.DeleteUserDiagnoses(ctx, userID); err != nil {
				return err
			}
			return q.DeleteUserDiagnosisUsage(ctx, userID)
		},
	})
	a.Account.RegisterPurger(account.Purger{
		// Devices were unbound when deletion was requested; what is left are hidden plants
		// with their readings, and the binding history.
		Name:   "plants, readings and binding history",
		Tables: []string{"device_bindings", "plants"},
		Purge: func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, _ time.Time) error {
			q := db.New(tx)
			if err := q.DeleteUserBindings(ctx, userID); err != nil {
				return err
			}
			return q.DeleteUserPlants(ctx, userID) // readings go with the plant (foreign key)
		},
	})
	a.Account.RegisterPurger(account.Purger{
		Name: "funnel events",
		// Events are kept for statistics but no longer point at a person.
		Tables: []string{"events"},
		Purge: func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, _ time.Time) error {
			return db.New(tx).DetachUserEvents(ctx, userID)
		},
	})
}
