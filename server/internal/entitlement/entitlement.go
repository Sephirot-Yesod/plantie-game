// Package entitlement answers one question for the rest of the code: is this user a
// member (VIP) right now?
//
// Membership can come from an Apple subscription, the points-funded trial pass or a manual
// grant; each writes a row with its own source. Callers never look at sources. Membership
// is read from the database on every request, never from the access token, so it takes
// effect (and ends) immediately.
package entitlement

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
)

// KindVIP is the only entitlement so far.
const KindVIP = "vip"

// Sources.
const (
	SourceApple     = "apple_subscription"
	SourceTrialPass = "trial_pass"
	SourceAdmin     = "admin_grant"
	SourceDev       = "dev"
)

// Status is a user's membership at one moment.
type Status struct {
	IsVIP bool
	// Until is when the membership ends; nil for free users and for membership without an end.
	Until   *time.Time
	Sources []string
}

// Tier returns "vip" or "free".
func (s Status) Tier() string {
	if s.IsVIP {
		return "vip"
	}
	return "free"
}

// Current returns the user's membership at now.
func Current(ctx context.Context, q *db.Queries, userID uuid.UUID, now time.Time) (Status, error) {
	rows, err := q.ListActiveEntitlements(ctx, db.ListActiveEntitlementsParams{UserID: userID, Kind: KindVIP, Now: now})
	if err != nil {
		return Status{}, err
	}
	status := Status{Sources: []string{}}
	if len(rows) == 0 {
		return status, nil
	}
	status.IsVIP = true
	openEnded := false
	seen := map[string]bool{}
	for _, r := range rows {
		if !seen[r.Source] {
			seen[r.Source] = true
			status.Sources = append(status.Sources, r.Source)
		}
		switch {
		case r.EndsAt == nil:
			openEnded = true
		case status.Until == nil || r.EndsAt.After(*status.Until):
			end := *r.EndsAt
			status.Until = &end
		}
	}
	if openEnded {
		status.Until = nil
	}
	sort.Strings(status.Sources)
	return status, nil
}

// Grant creates or renews the entitlement identified by (source, sourceRef).
func Grant(ctx context.Context, q *db.Queries, userID uuid.UUID, source, sourceRef string, startsAt time.Time, endsAt *time.Time, now time.Time) (db.Entitlement, error) {
	return q.UpsertEntitlement(ctx, db.UpsertEntitlementParams{
		ID:        uuid.Must(uuid.NewV7()),
		UserID:    userID,
		Kind:      KindVIP,
		Source:    source,
		SourceRef: sourceRef,
		StartsAt:  startsAt,
		EndsAt:    endsAt,
		Sandbox:   false,
		Metadata:  json.RawMessage(`{}`),
		Now:       now,
	})
}

// RevokeBySource ends every active entitlement of the user from one source.
func RevokeBySource(ctx context.Context, q *db.Queries, userID uuid.UUID, source, reason string, now time.Time) (int64, error) {
	return q.RevokeEntitlementsBySource(ctx, db.RevokeEntitlementsBySourceParams{
		UserID: userID, Source: source, Reason: reason, Now: now,
	})
}
