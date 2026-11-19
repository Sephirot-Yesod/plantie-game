// Package account is the signed-in user's own data: profile, preferences, and the
// two-stage account deletion required by the PRD (FR-12) and by App Review.
package account

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/entitlement"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/events"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/points"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
)

// Account status values (users.status).
const (
	StatusActive          = "active"
	StatusPendingDeletion = "pending_deletion"
	StatusDeleted         = "deleted"
)

// Error codes.
const (
	CodePendingDeletion    = "account_pending_deletion"
	CodeDeletionNotPending = "deletion_not_pending"
)

// Unbinder releases a user's devices. Implemented by the device service; an interface
// here keeps the dependency pointing one way.
type Unbinder interface {
	UnbindAllForUser(ctx context.Context, tx pgx.Tx, userID uuid.UUID, reason string, now time.Time) error
}

// Blobs stores profile pictures. Optional: without it the avatar endpoints answer 503.
type Blobs interface {
	Put(ctx context.Context, key string, data []byte, contentType string) error
	Delete(ctx context.Context, key string) error
}

// Purger erases one domain's data for a user when the account is finally deleted.
// Tables names every table with a user_id column the purger is responsible for; a test
// fails when a table with such a column is covered by no purger.
type Purger struct {
	Name   string
	Tables []string
	Purge  func(ctx context.Context, tx pgx.Tx, userID uuid.UUID, now time.Time) error
}

// Service implements the account use cases.
type Service struct {
	DB       *pg.DB
	Clock    clock.Clock
	Cfg      *config.Config
	Catalog  *i18n.Catalog
	Log      *slog.Logger
	Unbinder Unbinder
	Blobs    Blobs

	purgers []Purger
}

// RegisterPurger adds a purger. Purgers run in registration order.
func (s *Service) RegisterPurger(p Purger) { s.purgers = append(s.purgers, p) }

// Purgers returns the registered purgers.
func (s *Service) Purgers() []Purger { return append([]Purger(nil), s.purgers...) }

// View is everything GET /me returns.
type View struct {
	User       db.User
	Membership entitlement.Status
	Points     int64
	Quota      quota.Status
}

// Me loads the account view.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (*View, error) {
	return s.view(ctx, s.DB.Q(), userID)
}

func (s *Service) view(ctx context.Context, q *db.Queries, userID uuid.UUID) (*View, error) {
	user, err := q.GetUser(ctx, userID)
	if pg.NoRows(err) {
		return nil, httpx.Unauthorized()
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return s.viewOf(ctx, q, user)
}

func (s *Service) viewOf(ctx context.Context, q *db.Queries, user db.User) (*View, error) {
	now := s.Clock.Now()
	membership, err := entitlement.Current(ctx, q, user.ID, now)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	balance, err := points.Balance(ctx, q, user.ID)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	allowance, err := quota.Get(ctx, q, user.ID, s.Cfg.FreeDiagnosesPerMonth, membership.IsVIP, now, quota.Location(user.Timezone))
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return &View{User: user, Membership: membership, Points: balance, Quota: allowance}, nil
}

// Patch holds the fields of PATCH /me; nil means "leave unchanged".
type Patch struct {
	Nickname        *string
	Language        *string
	TemperatureUnit *string
	Timezone        *string
}

// Update changes profile fields.
func (s *Service) Update(ctx context.Context, userID uuid.UUID, p Patch) (*View, error) {
	params := db.UpdateUserProfileParams{ID: userID, Now: s.Clock.Now(), TemperatureUnit: p.TemperatureUnit}
	var invalid []httpx.Field

	if p.Nickname != nil {
		params.SetNickname = true
		if name := strings.TrimSpace(*p.Nickname); name != "" {
			params.Nickname = &name // an empty nickname clears it
		}
	}
	if p.Language != nil {
		code, ok := s.Catalog.Match(*p.Language)
		if !ok {
			invalid = append(invalid, httpx.Field{In: "body", Field: "language", Message: "is not a language this app is available in"})
		}
		params.Language = &code
	}
	if p.Timezone != nil {
		if !ValidTimezone(*p.Timezone) {
			invalid = append(invalid, httpx.Field{In: "body", Field: "timezone", Message: "is not an IANA time zone name"})
		}
		params.Timezone = p.Timezone
	}
	if len(invalid) > 0 {
		return nil, httpx.Invalid(invalid...)
	}

	user, err := s.DB.Q().UpdateUserProfile(ctx, params)
	if pg.NoRows(err) {
		return nil, httpx.Unauthorized()
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return s.viewOf(ctx, s.DB.Q(), user)
}

// ValidTimezone reports whether name is a usable IANA time zone.
func ValidTimezone(name string) bool {
	if name == "" || name == "Local" || len(name) > 64 {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

// RequestDeletion starts the deletion of an account (stage one). In one transaction it
// marks the account, unbinds its devices, ends every session and detaches its installs, so
// that from this moment nothing is readable and nothing is sent. The data itself is erased
// by PurgeDue once the grace period has passed; until then the owner can sign in again and
// withdraw.
func (s *Service) RequestDeletion(ctx context.Context, userID uuid.UUID, installationID *uuid.UUID) (db.User, error) {
	now := s.Clock.Now()
	purgeAfter := now.AddDate(0, 0, s.Cfg.AccountDeletionGraceDays)

	var user db.User
	err := s.DB.InTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		current, err := q.LockUser(ctx, userID)
		if err != nil {
			return err
		}
		if current.Status == StatusPendingDeletion {
			user = current // asking twice changes nothing
			return nil
		}
		if user, err = q.MarkUserPendingDeletion(ctx, db.MarkUserPendingDeletionParams{ID: userID, Now: now, PurgeAfter: purgeAfter}); err != nil {
			return err
		}
		if s.Unbinder != nil {
			if err := s.Unbinder.UnbindAllForUser(ctx, tx, userID, "account_deletion", now); err != nil {
				return err
			}
		}
		reason := "account_deletion"
		if _, err := q.RevokeUserSessions(ctx, db.RevokeUserSessionsParams{UserID: userID, Now: now, Reason: reason}); err != nil {
			return err
		}
		if err := q.UnlinkUserInstallations(ctx, userID); err != nil {
			return err
		}
		return events.Emit(ctx, q, events.AccountDeletionRequested, &userID, installationID, nil, now)
	})
	if pg.NoRows(err) {
		return db.User{}, httpx.Unauthorized()
	}
	if err != nil {
		return db.User{}, httpx.Internal(err)
	}
	return user, nil
}

// WithdrawDeletion makes a pending account active again. Devices unbound by the request
// stay unbound; binding one again within the retention period restores its plant.
func (s *Service) WithdrawDeletion(ctx context.Context, userID uuid.UUID) (*View, error) {
	now := s.Clock.Now()
	var user db.User
	err := s.DB.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		var err error
		if user, err = q.WithdrawUserDeletion(ctx, db.WithdrawUserDeletionParams{ID: userID, Now: now}); err != nil {
			return err
		}
		return events.Emit(ctx, q, events.AccountDeletionWithdrawn, &userID, nil, nil, now)
	})
	if pg.NoRows(err) {
		return nil, httpx.Err(http.StatusConflict, CodeDeletionNotPending)
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return s.viewOf(ctx, s.DB.Q(), user)
}

// PurgeDue erases accounts whose grace period has passed (stage two). Each account is
// purged in its own transaction; one failure does not stop the others. It returns how many
// accounts were erased.
func (s *Service) PurgeDue(ctx context.Context, now time.Time) (int, error) {
	ids, err := s.DB.Q().ListUsersDueForPurge(ctx, db.ListUsersDueForPurgeParams{Now: now, MaxRows: 200})
	if err != nil {
		return 0, err
	}
	purged := 0
	for _, id := range ids {
		done, err := s.purgeOne(ctx, id, now)
		if err != nil {
			s.Log.Error("account purge failed; will retry on the next sweep", "user_id", id.String(), "err", err)
			continue
		}
		if done {
			purged++
		}
	}
	return purged, nil
}

func (s *Service) purgeOne(ctx context.Context, userID uuid.UUID, now time.Time) (bool, error) {
	var avatarKey *string
	done := false
	err := s.DB.InTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		user, err := q.LockUser(ctx, userID)
		if err != nil {
			return err
		}
		// Re-check under the lock: the owner may have withdrawn a moment ago.
		if user.Status != StatusPendingDeletion || user.PurgeAfter == nil || user.PurgeAfter.After(now) {
			return nil
		}
		avatarKey = user.AvatarKey
		for _, p := range s.purgers {
			if err := p.Purge(ctx, tx, userID, now); err != nil {
				return err
			}
		}
		for _, identifier := range identifiers(user) {
			if err := q.DeleteOTP(ctx, identifier); err != nil {
				return err
			}
		}
		if _, err := q.AnonymiseUser(ctx, db.AnonymiseUserParams{ID: userID, Now: now}); err != nil {
			return err
		}
		done = true
		return events.Emit(ctx, q, events.AccountPurged, nil, nil, nil, now)
	})
	if err != nil {
		return false, err
	}
	if done && avatarKey != nil && s.Blobs != nil {
		if err := s.Blobs.Delete(ctx, *avatarKey); err != nil {
			s.Log.Warn("could not delete the avatar of a purged account", "key", *avatarKey, "err", err)
		}
	}
	return done, nil
}

// identifiers returns the sign-in identifiers of a user in the form auth_otps uses.
func identifiers(u db.User) []string {
	var out []string
	if u.Email != nil {
		out = append(out, "email:"+*u.Email)
	}
	if u.Phone != nil {
		out = append(out, "phone:"+*u.Phone)
	}
	return out
}
