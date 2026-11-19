// Package points implements the points ledger (PRD FR-8).
//
// The first pass only earns points (the first-bind bonus) and shows the history, but the
// shape is the one spending, holds and rolling expiry will need: a balance row that is the
// per-user lock, one lot per award with its own expiry, and an append-only ledger.
package points

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Earn rules (points_earn_rules.code). The rule code is also the ledger's reason.
const (
	RuleFirstBind = "first_bind"
)

// Why an award did not happen. Not errors: the caller's transaction continues.
const (
	SkippedRuleOff        = "rule_off"
	SkippedAlreadyAwarded = "already_awarded" // same dedupe key seen before for this user
	SkippedLimitReached   = "limit_reached"   // the rule's per-user limit
	SkippedAlreadyClaimed = "already_claimed" // a "once per X" guard is taken, possibly by another user
)

// AwardInput describes one award.
type AwardInput struct {
	UserID uuid.UUID
	Rule   string
	// DedupeKey makes the award idempotent for this user (unique with the user id).
	DedupeKey string
	// ClaimKeys are "once per X" guards shared by all users, for example
	// "first_bind:hw:<serial>" (one bonus per physical monitor). All must be free.
	ClaimKeys []string
	RefType   string
	RefID     string
	Now       time.Time
}

// AwardResult reports what happened.
type AwardResult struct {
	Awarded int64  // 0 when skipped
	Balance int64  // balance after the call
	Skipped string // one of the Skipped* reasons, or ""
}

var errClaimTaken = errors.New("claim taken")

// Award credits points according to an earn rule, inside the caller's transaction, so the
// award commits or rolls back together with whatever earned it. Amounts are decided by the
// server from the rule; callers cannot pass one.
func Award(ctx context.Context, tx pgx.Tx, in AwardInput) (AwardResult, error) {
	q := db.New(tx)

	if err := q.EnsurePointsAccount(ctx, db.EnsurePointsAccountParams{UserID: in.UserID, Now: in.Now}); err != nil {
		return AwardResult{}, err
	}
	// The account row is the per-user lock for everything that touches points.
	account, err := q.LockPointsAccount(ctx, in.UserID)
	if err != nil {
		return AwardResult{}, err
	}
	result := AwardResult{Balance: account.Balance}

	rule, err := q.GetEarnRule(ctx, in.Rule)
	if pg.NoRows(err) || (err == nil && (!rule.Enabled || rule.Amount == 0)) {
		result.Skipped = SkippedRuleOff
		return result, nil
	}
	if err != nil {
		return AwardResult{}, err
	}

	if _, err := q.FindLedgerByDedupe(ctx, db.FindLedgerByDedupeParams{UserID: in.UserID, DedupeKey: in.DedupeKey}); err == nil {
		result.Skipped = SkippedAlreadyAwarded
		return result, nil
	} else if !pg.NoRows(err) {
		return AwardResult{}, err
	}

	if rule.PerUserTotalLimit != nil {
		n, err := q.CountLedgerByReason(ctx, db.CountLedgerByReasonParams{UserID: in.UserID, ReasonCode: in.Rule})
		if err != nil {
			return AwardResult{}, err
		}
		if n >= int64(*rule.PerUserTotalLimit) {
			result.Skipped = SkippedLimitReached
			return result, nil
		}
	}

	// Take every guard or none: the nested transaction is a savepoint.
	err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		sq := db.New(sp)
		for _, key := range in.ClaimKeys {
			inserted, err := sq.InsertRewardClaim(ctx, db.InsertRewardClaimParams{ClaimKey: key, UserID: &in.UserID, Now: in.Now})
			if err != nil {
				return err
			}
			if inserted == 0 {
				return errClaimTaken
			}
		}
		return nil
	})
	if errors.Is(err, errClaimTaken) {
		result.Skipped = SkippedAlreadyClaimed
		return result, nil
	}
	if err != nil {
		return AwardResult{}, err
	}

	lotID := uuid.Must(uuid.NewV7())
	if err := q.InsertPointsLot(ctx, db.InsertPointsLotParams{
		ID: lotID, UserID: in.UserID, Source: "earn", RuleCode: &in.Rule, Amount: rule.Amount,
		Now: in.Now, ExpiresAt: in.Now.AddDate(0, int(rule.ExpiryMonths), 0), // calendar months, not 365 days
	}); err != nil {
		return AwardResult{}, err
	}
	balance, err := q.CreditPointsAccount(ctx, db.CreditPointsAccountParams{UserID: in.UserID, Amount: rule.Amount, Now: in.Now})
	if err != nil {
		return AwardResult{}, err
	}
	if err := q.InsertPointsLedger(ctx, db.InsertPointsLedgerParams{
		ID: uuid.Must(uuid.NewV7()), UserID: in.UserID, EntryType: "earn", Amount: rule.Amount, BalanceAfter: balance,
		ReasonCode: in.Rule, RefType: nonEmpty(in.RefType), RefID: nonEmpty(in.RefID), LotID: &lotID,
		DedupeKey: &in.DedupeKey, Now: in.Now,
	}); err != nil {
		return AwardResult{}, err
	}
	return AwardResult{Awarded: rule.Amount, Balance: balance}, nil
}

// Balance returns the user's current balance (0 when they never earned points).
func Balance(ctx context.Context, q *db.Queries, userID uuid.UUID) (int64, error) {
	return q.GetPointsBalance(ctx, userID)
}

// Purge removes a user's points when the account is erased. The "once per X" guards stay
// (they hold no personal data) so that deleting an account and registering again cannot
// earn the same bonus twice.
func Purge(ctx context.Context, q *db.Queries, userID uuid.UUID) error {
	if err := q.DeleteUserPoints(ctx, userID); err != nil {
		return err
	}
	return q.DetachUserRewardClaims(ctx, userID)
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
