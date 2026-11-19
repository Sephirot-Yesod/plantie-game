package points

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Handler serves the points endpoints.
type Handler struct {
	DB      *pg.DB
	Catalog *i18n.Catalog
}

type ledgerCursor struct {
	T  time.Time `json:"t"`
	ID uuid.UUID `json:"id"`
}

// GetPoints implements GET /points.
func (h *Handler) GetPoints(ctx context.Context, req apigen.GetPointsRequestObject) (apigen.GetPointsResponseObject, error) {
	user := httpx.User(ctx)
	limit := httpx.PageLimit(req.Params.Limit, 20, 100)

	params := db.ListPointsLedgerParams{UserID: user.UserID, MaxRows: limit + 1}
	if req.Params.Cursor != nil {
		var c ledgerCursor
		if err := httpx.DecodeCursor(*req.Params.Cursor, &c); err != nil {
			return nil, err
		}
		params.BeforeCreatedAt, params.BeforeID = &c.T, &c.ID
	}

	q := h.DB.Q()
	balance, err := Balance(ctx, q, user.UserID)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	rows, err := q.ListPointsLedger(ctx, params)
	if err != nil {
		return nil, httpx.Internal(err)
	}

	page := apigen.PointsPage{Balance: balance, Items: []apigen.PointsEntry{}}
	if int32(len(rows)) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		next := httpx.EncodeCursor(ledgerCursor{T: last.CreatedAt, ID: last.ID})
		page.NextCursor = &next
	}
	locale := httpx.Locale(ctx)
	for _, r := range rows {
		title, ok := h.Catalog.Lookup(locale, "srv.points.reason."+r.ReasonCode, nil)
		if !ok {
			title = h.Catalog.Text(locale, "srv.points.reason.other", nil)
		}
		page.Items = append(page.Items, apigen.PointsEntry{
			Id:           r.ID,
			Type:         r.EntryType,
			Amount:       r.Amount,
			BalanceAfter: r.BalanceAfter,
			Reason:       r.ReasonCode,
			Title:        title,
			ExpiresAt:    r.LotExpiresAt,
			CreatedAt:    r.CreatedAt,
		})
	}
	return apigen.GetPoints200JSONResponse(page), nil
}
