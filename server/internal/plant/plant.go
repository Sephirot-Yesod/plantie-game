// Package plant holds plant profiles and the plant-type (species) thresholds.
//
// A plant is what readings and diagnoses belong to. It is created when a device is bound
// (the prototype has no screen for it, see PRD issue 6 in the plan), hidden when the device
// is unbound, and removed for good when its retention period ends.
package plant

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// GenericSpecies is the profile every new plant starts with.
const GenericSpecies = "generic"

// Bands returns the comfort bands of a species row.
func Bands(s db.PlantSpecies) assess.Bands {
	return assess.Bands{
		Temperature:  assess.Band{Min: s.TempMin, IdealMin: s.TempIdealMin, IdealMax: s.TempIdealMax, Max: s.TempMax},
		Humidity:     assess.Band{Min: s.RhMin, IdealMin: s.RhIdealMin, IdealMax: s.RhIdealMax, Max: s.RhMax},
		SoilMoisture: assess.Band{Min: s.SoilMin, IdealMin: s.SoilIdealMin, IdealMax: s.SoilIdealMax, Max: s.SoilMax},
	}
}

// Service implements the plant use cases.
type Service struct {
	DB      *pg.DB
	Clock   clock.Clock
	Catalog *i18n.Catalog
}

// SpeciesName returns the localised name of a plant type.
func (s *Service) SpeciesName(locale, key string) string {
	if name, ok := s.Catalog.Lookup(locale, "srv.species."+key, nil); ok {
		return name
	}
	return key
}

// Species loads a plant type, falling back to the generic profile when the key is gone.
func (s *Service) Species(ctx context.Context, q *db.Queries, key string) (db.PlantSpecies, error) {
	row, err := q.GetSpecies(ctx, key)
	if pg.NoRows(err) && key != GenericSpecies {
		return q.GetSpecies(ctx, GenericSpecies)
	}
	return row, err
}

// Get returns one of the user's plants.
func (s *Service) Get(ctx context.Context, userID, plantID uuid.UUID) (db.Plant, error) {
	p, err := s.DB.Q().GetPlantForUser(ctx, db.GetPlantForUserParams{ID: plantID, UserID: userID})
	if pg.NoRows(err) {
		return db.Plant{}, httpx.NotFound()
	}
	if err != nil {
		return db.Plant{}, httpx.Internal(err)
	}
	return p, nil
}

// Patch holds the fields of PATCH /plants/{id}; nil means "leave unchanged".
type Patch struct {
	Name            *string
	Location        *string
	SpeciesKey      *string
	ReminderEnabled *bool
	ReminderTime    *string // "HH:MM"
}

// Update changes a plant.
func (s *Service) Update(ctx context.Context, userID, plantID uuid.UUID, p Patch) (db.Plant, error) {
	params := db.UpdatePlantParams{ID: plantID, UserID: userID, Now: s.Clock.Now(), WateringReminderEnabled: p.ReminderEnabled}
	var invalid []httpx.Field

	if p.Name != nil {
		name := strings.TrimSpace(*p.Name)
		if name == "" {
			invalid = append(invalid, httpx.Field{In: "body", Field: "name", Message: "must not be empty"})
		}
		params.Name = &name
	}
	if p.Location != nil {
		params.SetLocation = true
		if loc := strings.TrimSpace(*p.Location); loc != "" {
			params.Location = &loc // an empty location clears it
		}
	}
	if p.SpeciesKey != nil {
		row, err := s.DB.Q().GetSpecies(ctx, *p.SpeciesKey)
		if pg.NoRows(err) || (err == nil && !row.Enabled) {
			invalid = append(invalid, httpx.Field{In: "body", Field: "species_key", Message: "is not an available plant type"})
		} else if err != nil {
			return db.Plant{}, httpx.Internal(err)
		}
		params.SpeciesKey = p.SpeciesKey
	}
	if p.ReminderTime != nil {
		minute, ok := parseClock(*p.ReminderTime)
		if !ok {
			invalid = append(invalid, httpx.Field{In: "body", Field: "watering_reminder_time", Message: "must be HH:MM"})
		}
		params.WateringReminderMinute = &minute
	}
	if len(invalid) > 0 {
		return db.Plant{}, httpx.Invalid(invalid...)
	}

	row, err := s.DB.Q().UpdatePlant(ctx, params)
	if pg.NoRows(err) {
		return db.Plant{}, httpx.NotFound()
	}
	if err != nil {
		return db.Plant{}, httpx.Internal(err)
	}
	return row, nil
}

func parseClock(s string) (int16, bool) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return int16(t.Hour()*60 + t.Minute()), true
}

// NextReminder returns the next time the daily watering reminder is due, in the user's
// time zone. Built from calendar fields rather than by adding 24 hours, so it stays at the
// same wall-clock time across daylight-saving changes.
func NextReminder(minuteOfDay int16, now time.Time, loc *time.Location) time.Time {
	local := now.In(loc)
	next := time.Date(local.Year(), local.Month(), local.Day(), int(minuteOfDay)/60, int(minuteOfDay)%60, 0, 0, loc)
	if !next.After(now) {
		next = time.Date(local.Year(), local.Month(), local.Day()+1, int(minuteOfDay)/60, int(minuteOfDay)%60, 0, 0, loc)
	}
	return next.UTC()
}

// ToAPI converts a plant row to its wire form. deviceID is the bound device, if any.
func (s *Service) ToAPI(p db.Plant, deviceID *uuid.UUID, locale string, loc *time.Location) apigen.Plant {
	out := apigen.Plant{
		Id:          p.ID,
		Name:        p.Name,
		Location:    p.Location,
		SpeciesKey:  p.SpeciesKey,
		SpeciesName: s.SpeciesName(locale, p.SpeciesKey),
		DeviceId:    deviceID,
		WateringReminder: apigen.WateringReminder{
			Enabled:   p.WateringReminderEnabled,
			TimeLocal: fmt.Sprintf("%02d:%02d", p.WateringReminderMinute/60, p.WateringReminderMinute%60),
		},
		LastReadingAt: p.LastReadingAt,
		CreatedAt:     p.CreatedAt,
	}
	if p.WateringReminderEnabled {
		next := NextReminder(p.WateringReminderMinute, s.Clock.Now(), loc)
		out.WateringReminder.NextAt = &next
	}
	return out
}

// BandToAPI converts a band to its wire form.
func BandToAPI(b assess.Band) apigen.Band {
	return apigen.Band{Min: b.Min, IdealMin: b.IdealMin, IdealMax: b.IdealMax, Max: b.Max}
}

// ---- seed -----------------------------------------------------------------------------

type seedFile struct {
	Source     string                          `json:"source"`
	Categories map[string]map[string][]float64 `json:"categories"`
	Species    []struct {
		Key       string  `json:"key"`
		Category  string  `json:"category"`
		LatinName *string `json:"latin_name"`
	} `json:"species"`
}

// SeedSpecies loads seed/species.json. Safe to re-run. Rows whose source differs from the
// file's (for example values later supplied by product) are left alone.
func SeedSpecies(ctx context.Context, database *pg.DB, fsys fs.FS, name string, now time.Time) (int, error) {
	raw, err := fs.ReadFile(fsys, name)
	if err != nil {
		return 0, err
	}
	var file seedFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	q := database.Q()
	for i, sp := range file.Species {
		cat, ok := file.Categories[sp.Category]
		if !ok {
			return 0, fmt.Errorf("%s: species %q uses unknown category %q", name, sp.Key, sp.Category)
		}
		t, h, soil := cat["temperature"], cat["humidity"], cat["soil_moisture"]
		if len(t) != 4 || len(h) != 4 || len(soil) != 4 {
			return 0, fmt.Errorf("%s: category %q needs four numbers per metric", name, sp.Category)
		}
		if err := q.UpsertSpecies(ctx, db.UpsertSpeciesParams{
			Key: sp.Key, LatinName: sp.LatinName, Category: sp.Category,
			TempMin: t[0], TempIdealMin: t[1], TempIdealMax: t[2], TempMax: t[3],
			RhMin: h[0], RhIdealMin: h[1], RhIdealMax: h[2], RhMax: h[3],
			SoilMin: soil[0], SoilIdealMin: soil[1], SoilIdealMax: soil[2], SoilMax: soil[3],
			Source: file.Source, SortOrder: int32(i), Now: now,
		}); err != nil {
			return 0, fmt.Errorf("species %q: %w", sp.Key, err)
		}
	}
	return len(file.Species), nil
}
