package auth

import (
	"context"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
)

// Handler serves the sign-in and installation endpoints.
type Handler struct {
	Svc     *Service
	Account *account.Service
}

// RequestCode implements POST /auth/code.
func (h *Handler) RequestCode(ctx context.Context, req apigen.RequestCodeRequestObject) (apigen.RequestCodeResponseObject, error) {
	challenge, err := h.Svc.RequestCode(ctx, string(req.Body.Channel), req.Body.Identifier)
	if err != nil {
		return nil, err
	}
	return apigen.RequestCode200JSONResponse{
		ChallengeId:  challenge.ID,
		Channel:      challenge.Channel,
		ExpiresInS:   int32(challenge.ExpiresIn.Seconds()),
		ResendAfterS: int32(challenge.ResendAfter.Seconds()),
	}, nil
}

// VerifyCode implements POST /auth/verify.
func (h *Handler) VerifyCode(ctx context.Context, req apigen.VerifyCodeRequestObject) (apigen.VerifyCodeResponseObject, error) {
	result, err := h.Svc.VerifyCode(ctx, req.Body.ChallengeId, req.Body.Code)
	if err != nil {
		return nil, err
	}
	return apigen.VerifyCode200JSONResponse{
		Tokens:    tokensToAPI(result.Tokens),
		User:      h.Account.UserToAPI(result.User),
		IsNewUser: result.IsNewUser,
	}, nil
}

// RefreshSession implements POST /auth/refresh.
func (h *Handler) RefreshSession(ctx context.Context, req apigen.RefreshSessionRequestObject) (apigen.RefreshSessionResponseObject, error) {
	tokens, err := h.Svc.Refresh(ctx, req.Body.RefreshToken)
	if err != nil {
		return nil, err
	}
	return apigen.RefreshSession200JSONResponse(tokensToAPI(*tokens)), nil
}

// Logout implements POST /auth/logout.
func (h *Handler) Logout(ctx context.Context, _ apigen.LogoutRequestObject) (apigen.LogoutResponseObject, error) {
	if err := h.Svc.Logout(ctx, httpx.User(ctx)); err != nil {
		return nil, err
	}
	return apigen.Logout204Response{}, nil
}

func tokensToAPI(t Tokens) apigen.Tokens {
	return apigen.Tokens{
		AccessToken:  t.AccessToken,
		TokenType:    "Bearer",
		ExpiresInS:   int32(t.ExpiresIn.Seconds()),
		RefreshToken: t.RefreshToken,
	}
}

// PutInstallation implements PUT /installations/{installation_id}.
func (h *Handler) PutInstallation(ctx context.Context, req apigen.PutInstallationRequestObject) (apigen.PutInstallationResponseObject, error) {
	now := h.Svc.Clock.Now()
	body := req.Body
	params := db.UpsertInstallationParams{
		ID:          req.InstallationId,
		Platform:    string(body.Platform),
		AppVersion:  body.AppVersion,
		OsVersion:   body.OsVersion,
		DeviceModel: body.DeviceModel,
		Locale:      body.Locale,
		PushToken:   body.PushToken,
		Now:         now,
	}
	if body.Timezone != nil && account.ValidTimezone(*body.Timezone) {
		params.Timezone = body.Timezone
	}
	if body.PushEnvironment != nil {
		v := string(*body.PushEnvironment)
		params.PushEnvironment = &v
	}
	if body.PushAuthorization != nil {
		v := string(*body.PushAuthorization)
		params.PushAuthorization = &v
	}
	// Linked to the account when the call carried a valid token (see server wiring).
	if p := httpx.Info(ctx).Principal(); p != nil {
		params.UserID = &p.UserID
	}

	q := h.Svc.DB.Q()
	if body.PushToken != nil {
		if err := q.ClearPushTokenElsewhere(ctx, db.ClearPushTokenElsewhereParams{PushToken: *body.PushToken, ID: req.InstallationId}); err != nil {
			return nil, httpx.Internal(err)
		}
	}
	row, err := q.UpsertInstallation(ctx, params)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return apigen.PutInstallation200JSONResponse{
		Id:          row.ID,
		Platform:    row.Platform,
		Linked:      row.UserID != nil,
		FirstSeenAt: row.FirstSeenAt,
		LastSeenAt:  row.LastSeenAt,
	}, nil
}
