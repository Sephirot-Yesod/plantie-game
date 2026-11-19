// Package appconfig serves the static configuration the app reads before sign-in.
package appconfig

import (
	"context"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
)

// DeviceNameMaxLength is the PRD's limit for a device name (FR-5), counted in Unicode
// code points on both sides of the API.
const DeviceNameMaxLength = 20

// ReportIntervals are the reporting intervals a user may choose, in minutes (FR-2, FR-5).
var ReportIntervals = []int32{10, 30, 60}

// OTPCodeLength is the number of digits in a sign-in code.
const OTPCodeLength = 6

// Handler implements the meta endpoints.
type Handler struct {
	Cfg     *config.Config
	Catalog *i18n.Catalog
	Clock   clock.Clock
}

// GetAppConfig implements GET /app/config.
func (h *Handler) GetAppConfig(_ context.Context, _ apigen.GetAppConfigRequestObject) (apigen.GetAppConfigResponseObject, error) {
	return apigen.GetAppConfig200JSONResponse{
		MinAppVersion: h.Cfg.MinAppVersion,
		Legal: apigen.LegalLinks{
			TermsUrl:   h.Cfg.LegalTermsURL,
			PrivacyUrl: h.Cfg.LegalPrivacyURL,
			SupportUrl: h.Cfg.SupportURL,
		},
		Locales:       h.Catalog.LocaleCodes(),
		DefaultLocale: h.Catalog.Default(),
		Auth: apigen.AuthMethods{
			Email:        h.Cfg.AuthEmailEnabled,
			Phone:        h.Cfg.AuthPhoneEnabled,
			CodeLength:   OTPCodeLength,
			ResendAfterS: int32(h.Cfg.OTPResendAfter.Seconds()),
		},
		Limits: apigen.Limits{
			FreeDiagnosesPerMonth: int32(h.Cfg.FreeDiagnosesPerMonth),
			MaxDevicesPerAccount:  int32(h.Cfg.MaxDevicesPerAccount),
			DeviceNameMaxLength:   DeviceNameMaxLength,
			ReportIntervalsMin:    append([]int32(nil), ReportIntervals...),
			OfflineAfterS:         int32(h.Cfg.DeviceOfflineAfter.Seconds()),
			ReadingsMaxBatch:      int32(h.Cfg.IngestMaxBatch),

			UnbindRetentionDays:      int32(h.Cfg.UnbindRetentionDays),
			AccountDeletionGraceDays: int32(h.Cfg.AccountDeletionGraceDays),
			AvatarMaxBytes:           account.MaxAvatarBytes,
		},
		ServerTime: h.Clock.Now(),
	}, nil
}
