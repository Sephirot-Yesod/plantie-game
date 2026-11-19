package plant

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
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

// ListSpecies implements GET /species.
func (h *Handler) ListSpecies(ctx context.Context, req apigen.ListSpeciesRequestObject) (apigen.ListSpeciesResponseObject, error) {
	rows, err := h.Svc.DB.Q().ListSpecies(ctx)
	if err != nil {
		return nil, httpx.Internal(err)
	}
	locale := httpx.Locale(ctx)
	needle := ""
	if req.Params.Q != nil {
		needle = strings.ToLower(strings.TrimSpace(*req.Params.Q))
	}
	items := make([]apigen.Species, 0, len(rows))
	for _, row := range rows {
		name := h.Svc.SpeciesName(locale, row.Key)
		if needle != "" {
			latin := ""
			if row.LatinName != nil {
				latin = strings.ToLower(*row.LatinName)
			}
			if !strings.Contains(strings.ToLower(name), needle) && !strings.Contains(latin, needle) {
				continue
			}
		}
		bands := Bands(row)
		items = append(items, apigen.Species{
			Key:             row.Key,
			Name:            name,
			LatinName:       row.LatinName,
			Category:        row.Category,
			TemperatureC:    BandToAPI(bands.Temperature),
			HumidityPct:     BandToAPI(bands.Humidity),
			SoilMoisturePct: BandToAPI(bands.SoilMoisture),
		})
	}
	return apigen.ListSpecies200JSONResponse{Items: items}, nil
}
