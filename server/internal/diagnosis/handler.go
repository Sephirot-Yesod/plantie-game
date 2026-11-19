package diagnosis

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
)

// Handler serves the diagnosis endpoints.
type Handler struct {
	Svc *Service
}

func (h *Handler) reader(ctx context.Context) (Reader, error) {
	user := httpx.User(ctx)
	vip, err := h.Svc.IsVIP(ctx, user.UserID)
	if err != nil {
		return Reader{}, err
	}
	return Reader{Locale: httpx.Locale(ctx), TemperatureUnit: user.TemperatureUnit, IsVIP: vip}, nil
}

func (h *Handler) render(ctx context.Context, d db.Diagnosis) (apigen.Diagnosis, error) {
	reader, err := h.reader(ctx)
	if err != nil {
		return apigen.Diagnosis{}, err
	}
	out, err := h.Svc.Render(d, reader)
	if err != nil {
		return apigen.Diagnosis{}, httpx.Internal(err)
	}
	return out, nil
}

// GetDiagnosisQuota implements GET /diagnosis-quota.
func (h *Handler) GetDiagnosisQuota(ctx context.Context, _ apigen.GetDiagnosisQuotaRequestObject) (apigen.GetDiagnosisQuotaResponseObject, error) {
	status, err := h.Svc.Quota(ctx, httpx.User(ctx))
	if err != nil {
		return nil, err
	}
	return apigen.GetDiagnosisQuota200JSONResponse(account.QuotaToAPI(status)), nil
}

// CreateDiagnosis implements POST /diagnoses.
func (h *Handler) CreateDiagnosis(ctx context.Context, req apigen.CreateDiagnosisRequestObject) (apigen.CreateDiagnosisResponseObject, error) {
	d, err := h.Svc.Create(ctx, httpx.User(ctx), req.Body.PlantId, req.Params.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	out, err := h.render(ctx, d)
	if err != nil {
		return nil, err
	}
	return apigen.CreateDiagnosis200JSONResponse(out), nil
}

// GetDiagnosis implements GET /diagnoses/{diagnosis_id}. Reading a report is free.
func (h *Handler) GetDiagnosis(ctx context.Context, req apigen.GetDiagnosisRequestObject) (apigen.GetDiagnosisResponseObject, error) {
	d, err := h.Svc.Get(ctx, httpx.User(ctx).UserID, req.DiagnosisId)
	if err != nil {
		return nil, err
	}
	out, err := h.render(ctx, d)
	if err != nil {
		return nil, err
	}
	return apigen.GetDiagnosis200JSONResponse(out), nil
}

type listCursor struct {
	T  time.Time `json:"t"`
	ID uuid.UUID `json:"id"`
}

// ListDiagnoses implements GET /diagnoses.
func (h *Handler) ListDiagnoses(ctx context.Context, req apigen.ListDiagnosesRequestObject) (apigen.ListDiagnosesResponseObject, error) {
	limit := httpx.PageLimit(req.Params.Limit, 20, 100)
	var beforeAt *time.Time
	var beforeID *uuid.UUID
	if req.Params.Cursor != nil {
		var c listCursor
		if err := httpx.DecodeCursor(*req.Params.Cursor, &c); err != nil {
			return nil, err
		}
		beforeAt, beforeID = &c.T, &c.ID
	}
	rows, err := h.Svc.List(ctx, httpx.User(ctx).UserID, beforeAt, beforeID, limit+1)
	if err != nil {
		return nil, err
	}
	page := apigen.DiagnosisPage{Items: make([]apigen.DiagnosisSummary, 0, len(rows))}
	if int32(len(rows)) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next := httpx.EncodeCursor(listCursor{T: last.CreatedAt, ID: last.ID})
		page.NextCursor = &next
	}
	reader := Reader{Locale: httpx.Locale(ctx)}
	for _, d := range rows {
		page.Items = append(page.Items, h.Svc.Summary(d, reader))
	}
	return apigen.ListDiagnoses200JSONResponse(page), nil
}
