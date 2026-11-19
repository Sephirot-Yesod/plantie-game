package account

import (
	"context"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/entitlement"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
)

// Handler serves the /me endpoints.
type Handler struct {
	Svc *Service
}

// GetMe implements GET /me.
func (h *Handler) GetMe(ctx context.Context, _ apigen.GetMeRequestObject) (apigen.GetMeResponseObject, error) {
	view, err := h.Svc.Me(ctx, httpx.User(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return apigen.GetMe200JSONResponse(h.Svc.ToAPI(view)), nil
}

// UpdateMe implements PATCH /me.
func (h *Handler) UpdateMe(ctx context.Context, req apigen.UpdateMeRequestObject) (apigen.UpdateMeResponseObject, error) {
	patch := Patch{Nickname: req.Body.Nickname, Language: req.Body.Language, Timezone: req.Body.Timezone}
	if req.Body.TemperatureUnit != nil {
		unit := string(*req.Body.TemperatureUnit)
		patch.TemperatureUnit = &unit
	}
	view, err := h.Svc.Update(ctx, httpx.User(ctx).UserID, patch)
	if err != nil {
		return nil, err
	}
	return apigen.UpdateMe200JSONResponse(h.Svc.ToAPI(view)), nil
}

// RequestDeletion implements POST /me/deletion.
func (h *Handler) RequestDeletion(ctx context.Context, _ apigen.RequestDeletionRequestObject) (apigen.RequestDeletionResponseObject, error) {
	info := httpx.Info(ctx)
	user, err := h.Svc.RequestDeletion(ctx, httpx.User(ctx).UserID, info.InstallationID)
	if err != nil {
		return nil, err
	}
	status := deletionStatus(user)
	if status == nil {
		return nil, httpx.Internal(nil)
	}
	return apigen.RequestDeletion200JSONResponse(*status), nil
}

// WithdrawDeletion implements DELETE /me/deletion.
func (h *Handler) WithdrawDeletion(ctx context.Context, _ apigen.WithdrawDeletionRequestObject) (apigen.WithdrawDeletionResponseObject, error) {
	view, err := h.Svc.WithdrawDeletion(ctx, httpx.User(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return apigen.WithdrawDeletion200JSONResponse(h.Svc.ToAPI(view)), nil
}

// PutAvatar implements PUT /me/avatar.
func (h *Handler) PutAvatar(ctx context.Context, req apigen.PutAvatarRequestObject) (apigen.PutAvatarResponseObject, error) {
	view, err := h.Svc.SetAvatar(ctx, httpx.User(ctx).UserID, req.Body)
	if err != nil {
		return nil, err
	}
	return apigen.PutAvatar200JSONResponse(h.Svc.ToAPI(view)), nil
}

// DeleteAvatar implements DELETE /me/avatar.
func (h *Handler) DeleteAvatar(ctx context.Context, _ apigen.DeleteAvatarRequestObject) (apigen.DeleteAvatarResponseObject, error) {
	view, err := h.Svc.RemoveAvatar(ctx, httpx.User(ctx).UserID)
	if err != nil {
		return nil, err
	}
	return apigen.DeleteAvatar200JSONResponse(h.Svc.ToAPI(view)), nil
}

// ToAPI converts the account view to its wire form.
func (s *Service) ToAPI(v *View) apigen.Me {
	return apigen.Me{
		User:           s.UserToAPI(v.User),
		Membership:     MembershipToAPI(v.Membership),
		PointsBalance:  v.Points,
		DiagnosisQuota: QuotaToAPI(v.Quota),
	}
}

// UserToAPI converts a user row to its wire form.
func (s *Service) UserToAPI(u db.User) apigen.User {
	out := apigen.User{
		Id:              u.ID,
		Email:           u.Email,
		Phone:           u.Phone,
		Nickname:        u.Nickname,
		Language:        u.Language,
		TemperatureUnit: apigen.TemperatureUnit(u.TemperatureUnit),
		Timezone:        u.Timezone,
		Role:            u.Role,
		Status:          u.Status,
		Deletion:        deletionStatus(u),
		CreatedAt:       u.CreatedAt,
	}
	if u.AvatarKey != nil && s.Cfg.MediaPublicBaseURL != "" {
		url := s.Cfg.MediaPublicBaseURL + "/" + *u.AvatarKey
		out.AvatarUrl = &url
	}
	return out
}

func deletionStatus(u db.User) *apigen.DeletionStatus {
	if u.Status != StatusPendingDeletion || u.DeletionRequestedAt == nil || u.PurgeAfter == nil {
		return nil
	}
	return &apigen.DeletionStatus{RequestedAt: *u.DeletionRequestedAt, PurgeAfter: *u.PurgeAfter}
}

// MembershipToAPI converts membership to its wire form.
func MembershipToAPI(m entitlement.Status) apigen.Membership {
	sources := m.Sources
	if sources == nil {
		sources = []string{}
	}
	return apigen.Membership{Tier: m.Tier(), IsVip: m.IsVIP, VipUntil: m.Until, Sources: sources}
}

// QuotaToAPI converts the diagnosis allowance to its wire form.
func QuotaToAPI(q quota.Status) apigen.DiagnosisQuota {
	return apigen.DiagnosisQuota{
		Unlimited: q.Unlimited,
		Limit:     q.Limit,
		Used:      q.Used,
		Remaining: q.Remaining,
		Period:    q.Period,
		ResetsAt:  q.ResetsAt,
	}
}
