package plant

import (
	"context"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/quota"
)

// Handler serves the plant and species endpoints.
type Handler struct {
	Svc *Service
}

// deviceOf returns the device currently bound to a plant, if any.
func (h *Handler) deviceOf(ctx context.Context, plantID uuid.UUID) *uuid.UUID {
	row, err := h.Svc.DB.Q().GetBoundDeviceForPlant(ctx, plantID)
	if err != nil {
		return nil
	}
	return &row.Device.ID
}

func (h *Handler) toAPI(ctx context.Context, p db.Plant) apigen.Plant {
	user := httpx.User(ctx)
	return h.Svc.ToAPI(p, h.deviceOf(ctx, p.ID), httpx.Locale(ctx), quota.Location(user.Timezone))
}

// ListPlants implements GET /plants.
func (h *Handler) ListPlants(ctx context.Context, _ apigen.ListPlantsRequestObject) (apigen.ListPlantsResponseObject, error) {
	rows, err := h.Svc.DB.Q().ListPlantsForUser(ctx, httpx.User(ctx).UserID)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	items := make([]apigen.Plant, 0, len(rows))
	for _, p := range rows {
		items = append(items, h.toAPI(ctx, p))
	}
	return apigen.ListPlants200JSONResponse{Items: items}, nil
}

// GetPlant implements GET /plants/{plant_id}.
func (h *Handler) GetPlant(ctx context.Context, req apigen.GetPlantRequestObject) (apigen.GetPlantResponseObject, error) {
	p, err := h.Svc.Get(ctx, httpx.User(ctx).UserID, req.PlantId)
	if err != nil {
		return nil, err
	}
	return apigen.GetPlant200JSONResponse(h.toAPI(ctx, p)), nil
}

// UpdatePlant implements PATCH /plants/{plant_id}.
func (h *Handler) UpdatePlant(ctx context.Context, req apigen.UpdatePlantRequestObject) (apigen.UpdatePlantResponseObject, error) {
	p, err := h.Svc.Update(ctx, httpx.User(ctx).UserID, req.PlantId, Patch{
		Name:            req.Body.Name,
		Location:        req.Body.Location,
		SpeciesKey:      req.Body.SpeciesKey,
		ReminderEnabled: req.Body.WateringReminderEnabled,
		ReminderTime:    req.Body.WateringReminderTime,
	})
	if err != nil {
		return nil, err
	}
	return apigen.UpdatePlant200JSONResponse(h.toAPI(ctx, p)), nil
}

// speciesCursor is where a page of plant types starts. The list does not change between
// requests (it is seed data), so a plain position is a stable cursor.
type speciesCursor struct {
	Offset int32 `json:"o"`
}

// ListSpecies implements GET /species.
func (h *Handler) ListSpecies(ctx context.Context, req apigen.ListSpeciesRequestObject) (apigen.ListSpeciesResponseObject, error) {
	var from speciesCursor
	if req.Params.Cursor != nil {
		if err := httpx.DecodeCursor(*req.Params.Cursor, &from); err != nil {
			return nil, err
		}
		if from.Offset < 0 || from.Offset > 100_000 {
			return nil, httpx.Invalid(httpx.Field{In: "query", Field: "cursor", Message: "is not a cursor returned by this API"})
		}
	}
	limit := httpx.PageLimit(req.Params.Limit, speciesPageDefault, 100)
	text := ""
	if req.Params.Q != nil {
		text = *req.Params.Q
	}
	locale := httpx.Locale(ctx)
	rows, more, err := h.Svc.SearchSpecies(ctx, locale, text, from.Offset, limit)
	if err != nil {
		return nil, err
	}
	out := apigen.ListSpecies200JSONResponse{Items: make([]apigen.Species, 0, len(rows))}
	for _, row := range rows {
		out.Items = append(out.Items, h.Svc.SpeciesToAPI(row, locale))
	}
	if more {
		next := httpx.EncodeCursor(speciesCursor{Offset: from.Offset + int32(len(rows))})
		out.NextCursor = &next
	}
	return out, nil
}

// GetSpecies implements GET /species/{species_key}.
func (h *Handler) GetSpecies(ctx context.Context, req apigen.GetSpeciesRequestObject) (apigen.GetSpeciesResponseObject, error) {
	row, err := h.Svc.DB.Q().GetSpecies(ctx, req.SpeciesKey)
	if pg.NoRows(err) || (err == nil && !row.Enabled) {
		return nil, httpx.NotFound()
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	return apigen.GetSpecies200JSONResponse(h.Svc.SpeciesToAPI(row, httpx.Locale(ctx))), nil
}
