// Package condition answers "how is the plant doing right now". It is the one evaluation
// that the app's home screen and the face on the monitor both show, so the two cannot
// disagree.
package condition

import (
	"context"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/assess"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/db"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/mood"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/telemetry"
)

// Evaluator puts the pieces together: the plant type's ranges, the latest reading, whether
// the monitor is still reporting, and the hour where the owner lives.
type Evaluator struct {
	Plants    *plant.Service
	Telemetry *telemetry.Service
	Devices   *device.Service
}

// Snapshot is the condition of one plant at one moment.
type Snapshot struct {
	// Latest is nil until the first reading has arrived.
	Latest *telemetry.Reading
	// Bands are the ranges the reading was judged by: the plant type's, with air humidity
	// worked out for the temperature of the reading.
	Bands  assess.Bands
	Online bool
	Mood   mood.Result
}

// Now evaluates the plant bound to a monitor. loc is the owner's time zone: without a
// problem to show, the plant dozes and sleeps at night.
func (e *Evaluator) Now(ctx context.Context, q *db.Queries, b device.Bound, p db.Plant, loc *time.Location, now time.Time) (Snapshot, error) {
	species, err := e.Plants.Species(ctx, q, p.SpeciesKey)
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Bands: plant.Bands(species), Online: e.Devices.Online(b, now)}
	if snap.Latest, err = e.Telemetry.Latest(ctx, p.ID); err != nil {
		return Snapshot{}, err
	}
	var reading *mood.Reading
	if l := snap.Latest; l != nil {
		reading = &mood.Reading{Temperature: l.TemperatureC, Humidity: l.HumidityPct, SoilMoisture: l.SoilMoisturePct}
		snap.Bands = snap.Bands.At(l.TemperatureC)
	}
	snap.Mood = mood.Evaluate(reading, snap.Online, snap.Bands, now.In(loc).Hour())
	return snap, nil
}
