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
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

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

// Bands returns the comfort bands of a species row. Use Bands(...).At(temperature) to judge
// a reading: the humidity band depends on how warm the air is.
func Bands(s db.PlantSpecies) assess.Bands {
	b := assess.Bands{
		Temperature:  assess.Band{Min: s.TempMin, IdealMin: s.TempIdealMin, IdealMax: s.TempIdealMax, Max: s.TempMax},
		Humidity:     assess.Band{Min: s.RhMin, IdealMin: s.RhIdealMin, IdealMax: s.RhIdealMax, Max: s.RhMax},
		SoilMoisture: assess.Band{Min: s.SoilMin, IdealMin: s.SoilIdealMin, IdealMax: s.SoilIdealMax, Max: s.SoilMax},
	}
	if s.VpdMin != nil && s.VpdIdealMin != nil && s.VpdIdealMax != nil && s.VpdMax != nil {
		b.VPD = &assess.Band{Min: *s.VpdMin, IdealMin: *s.VpdIdealMin, IdealMax: *s.VpdIdealMax, Max: *s.VpdMax}
	}
	return b
}

// Service implements the plant use cases.
type Service struct {
	DB      *pg.DB
	Clock   clock.Clock
	Catalog *i18n.Catalog

	// Names of all plant types by key. There are about 1,100 and they change only when the
	// seed is loaded, so they are kept in memory and re-read every few minutes.
	namesMu     sync.Mutex
	names       map[string]speciesNames
	namesLoaded time.Time
}

type speciesNames struct{ latin, common string }

// How long the in-memory names of plant types are used before they are read again.
const speciesNamesTTL = 5 * time.Minute

func (s *Service) speciesNames(key string) (speciesNames, bool) {
	s.namesMu.Lock()
	defer s.namesMu.Unlock()
	// Wall time on purpose: this is the age of a cache, not business time.
	if s.names == nil || time.Since(s.namesLoaded) > speciesNamesTTL {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		rows, err := s.DB.Q().ListSpeciesNames(ctx)
		cancel()
		if err == nil {
			names := make(map[string]speciesNames, len(rows))
			for _, r := range rows {
				n := speciesNames{}
				if r.LatinName != nil {
					n.latin = *r.LatinName
				}
				if r.CommonName != nil {
					n.common = *r.CommonName
				}
				names[r.Key] = n
			}
			s.names, s.namesLoaded = names, time.Now()
		} else if s.names == nil {
			return speciesNames{}, false // nothing to fall back on; the caller shows the key
		}
	}
	n, ok := s.names[key]
	return n, ok
}

// SpeciesName returns what to call a plant type in a language: its translated name where
// one exists, otherwise the English common name, otherwise the Latin name.
func (s *Service) SpeciesName(locale, key string) string {
	if name, ok := s.Catalog.Lookup(locale, "srv.species."+key, nil); ok {
		return name
	}
	if n, ok := s.speciesNames(key); ok {
		if n.common != "" {
			return n.common
		}
		if n.latin != "" {
			return n.latin
		}
	}
	return key
}

// speciesPageDefault is how many plant types GET /species returns when not told.
const speciesPageDefault = 30

// SearchSpecies returns one page of plant types and whether more follow. text is what the
// user typed (may be empty); it is matched against Latin and English names in the
// database and against translated names in the language catalogue.
func (s *Service) SearchSpecies(ctx context.Context, locale, text string, offset, limit int32) ([]db.PlantSpecies, bool, error) {
	params := db.SearchSpeciesParams{PageOffset: offset, PageLimit: limit + 1, Keys: []string{}}
	if text = strings.TrimSpace(text); text != "" {
		escaped := likeEscaper.Replace(text)
		params.Pattern, params.Prefix = "%"+escaped+"%", escaped+"%"
		needle := strings.ToLower(text)
		for key, name := range s.Catalog.WithPrefix(locale, "srv.species.") {
			if strings.Contains(strings.ToLower(name), needle) {
				params.Keys = append(params.Keys, strings.TrimPrefix(key, "srv.species."))
			}
		}
	}
	rows, err := s.DB.Q().SearchSpecies(ctx, params)
	if err != nil {
		return nil, false, httpx.Internal(err)
	}
	more := len(rows) > int(limit)
	if more {
		rows = rows[:limit]
	}
	return rows, more, nil
}

// likeEscaper makes user text literal inside a LIKE pattern.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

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

// SpeciesToAPI converts a plant type to its wire form.
func (s *Service) SpeciesToAPI(row db.PlantSpecies, locale string) apigen.Species {
	bands := Bands(row)
	return apigen.Species{
		Key:             row.Key,
		Name:            s.SpeciesName(locale, row.Key),
		LatinName:       row.LatinName,
		CommonName:      row.CommonName,
		Genus:           row.Genus,
		Rank:            row.Rank,
		WaterNeeds:      row.WaterNeeds,
		Confidence:      row.Confidence,
		TemperatureC:    BandToAPI(bands.Temperature),
		HumidityPct:     BandToAPI(bands.Humidity),
		SoilMoisturePct: BandToAPI(bands.SoilMoisture),
	}
}

// BandToAPI converts a band to its wire form.
func BandToAPI(b assess.Band) apigen.Band {
	return apigen.Band{Min: b.Min, IdealMin: b.IdealMin, IdealMax: b.IdealMax, Max: b.Max}
}

// ---- seed -----------------------------------------------------------------------------

// seedFile is seed/species.json, written by cmd/speciesimport. Every band is
// [min, ideal_min, ideal_max, max].
type seedFile struct {
	Source  string        `json:"source"`
	Species []seedSpecies `json:"species"`
}

type seedSpecies struct {
	Key         string    `json:"key"`
	Rank        string    `json:"rank"`
	LatinName   *string   `json:"latin_name"`
	Genus       *string   `json:"genus"`
	CommonName  *string   `json:"common_name"`
	WaterNeeds  string    `json:"water_needs"`
	Confidence  *string   `json:"confidence"`
	Temperature []float64 `json:"temperature"`
	VPD         []float64 `json:"vpd"`
	Humidity    []float64 `json:"humidity"`
	Soil        []float64 `json:"soil_moisture"`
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
	if file.Source == "" || len(file.Species) == 0 {
		return 0, fmt.Errorf("%s: no source or no plant types", name)
	}
	// One transaction: about 1,100 rows, and a half-loaded table would be worse than the old one.
	err = database.InTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		for i, sp := range file.Species {
			if len(sp.Temperature) != 4 || len(sp.Humidity) != 4 || len(sp.Soil) != 4 || (sp.VPD != nil && len(sp.VPD) != 4) {
				return fmt.Errorf("%s: plant type %q needs four numbers per band", name, sp.Key)
			}
			params := db.UpsertSpeciesParams{
				Key: sp.Key, Rank: sp.Rank, LatinName: sp.LatinName, Genus: sp.Genus, CommonName: sp.CommonName,
				WaterNeeds: sp.WaterNeeds, Confidence: sp.Confidence,
				TempMin: sp.Temperature[0], TempIdealMin: sp.Temperature[1], TempIdealMax: sp.Temperature[2], TempMax: sp.Temperature[3],
				RhMin: sp.Humidity[0], RhIdealMin: sp.Humidity[1], RhIdealMax: sp.Humidity[2], RhMax: sp.Humidity[3],
				SoilMin: sp.Soil[0], SoilIdealMin: sp.Soil[1], SoilIdealMax: sp.Soil[2], SoilMax: sp.Soil[3],
				Source: file.Source, SortOrder: int32(i), Now: now,
			}
			if sp.VPD != nil {
				params.VpdMin, params.VpdIdealMin, params.VpdIdealMax, params.VpdMax = &sp.VPD[0], &sp.VPD[1], &sp.VPD[2], &sp.VPD[3]
			}
			if err := q.UpsertSpecies(ctx, params); err != nil {
				return fmt.Errorf("plant type %q: %w", sp.Key, err)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(file.Species), nil
}
