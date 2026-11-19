// Package quota is the free diagnosis allowance (PRD FR-4, section 6.2):
// remaining = limit - used(calendar month); members have no limit.
//
// The month is the calendar month in the account's time zone, and the counter lives in its
// own table so that unbinding a device (which removes the plant's reports) cannot reset it.
// Only diagnoses made on the free tier are counted; a member's diagnoses never use the
// allowance, also not in a month where the membership later ends.
package quota

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Status is the allowance at one moment.
type Status struct {
	Unlimited bool
	Limit     int32
	Used      int32
	Remaining int32
	Period    string // "2026-11"
	ResetsAt  time.Time
}

// Period returns the allowance period containing now in loc, and when the next one starts.
func Period(now time.Time, loc *time.Location) (period string, resetsAt time.Time) {
	local := now.In(loc)
	period = local.Format("2006-01")
	resetsAt = time.Date(local.Year(), local.Month()+1, 1, 0, 0, 0, 0, loc).UTC()
	return period, resetsAt
}

// Get reports the allowance of a user.
func Get(ctx context.Context, q *db.Queries, userID uuid.UUID, limit int, vip bool, now time.Time, loc *time.Location) (Status, error) {
	period, resetsAt := Period(now, loc)
	used, err := q.GetDiagnosisUsage(ctx, db.GetDiagnosisUsageParams{UserID: userID, Period: period})
	if err != nil {
		return Status{}, err
	}
	remaining := int32(limit) - used
	if remaining < 0 {
		remaining = 0
	}
	return Status{
		Unlimited: vip,
		Limit:     int32(limit),
		Used:      used,
		Remaining: remaining,
		Period:    period,
		ResetsAt:  resetsAt,
	}, nil
}

// Charge takes one diagnosis from the period's allowance. ok is false when none is left.
// It must run in the same transaction as the insert of the diagnosis it pays for.
func Charge(ctx context.Context, q *db.Queries, userID uuid.UUID, period string, limit int, now time.Time) (used int32, ok bool, err error) {
	if limit <= 0 {
		return 0, false, nil // the insert branch of the upsert would otherwise let one through
	}
	used, err = q.ChargeDiagnosisUsage(ctx, db.ChargeDiagnosisUsageParams{
		UserID: userID, Period: period, Now: now, MaxUsed: int32(limit),
	})
	if pg.NoRows(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return used, true, nil
}

// Location returns the time zone to use for a user: their own, or UTC when it is unknown.
func Location(timezone string) *time.Location {
	if loc, err := time.LoadLocation(timezone); err == nil && timezone != "" {
		return loc
	}
	return time.UTC
}
