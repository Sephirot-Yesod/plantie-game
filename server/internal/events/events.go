// Package events records funnel events for the PRD's key journeys (binding success rate,
// diagnosis starts, later order conversion). Events are written by the server inside the
// transaction that did the work, so they can neither be lost nor describe work that was
// rolled back.
package events

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
)

// Event names. Names are stable: analytics queries depend on them.
const (
	UserRegistered           = "user_registered"
	SignedIn                 = "signed_in"
	DeviceBound              = "device_bound"
	DeviceBindFailed         = "device_bind_failed"
	DeviceUnbound            = "device_unbound"
	DiagnosisCreated         = "diagnosis_created"
	DiagnosisBlockedQuota    = "diagnosis_blocked_quota"
	AccountDeletionRequested = "account_deletion_requested"
	AccountDeletionWithdrawn = "account_deletion_withdrawn"
	AccountPurged            = "account_purged"
)

// Emit stores one event. props must not contain personal data: events outlive accounts.
func Emit(ctx context.Context, q *db.Queries, name string, userID, installationID *uuid.UUID, props map[string]any, now time.Time) error {
	raw := json.RawMessage(`{}`)
	if len(props) > 0 {
		encoded, err := json.Marshal(props)
		if err != nil {
			return err
		}
		raw = encoded
	}
	return q.InsertEvent(ctx, db.InsertEventParams{
		ID:             uuid.Must(uuid.NewV7()),
		Name:           name,
		UserID:         userID,
		InstallationID: installationID,
		Props:          raw,
		Now:            now,
	})
}
