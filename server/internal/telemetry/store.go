// Package telemetry ingests sensor readings and serves history (PRD FR-2, FR-3).
package telemetry

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The readings table is written with hand-written SQL rather than sqlc: the batch insert
// needs arrays with NULL elements and the history query returns nullable aggregates,
// neither of which the generated code expresses well. Everything about readings goes
// through this file, so the table could be swapped for a time-series database later
// without touching the service.

// Reading is one stored sample. Nil fields were not measured.
type Reading struct {
	MeasuredAt      time.Time
	TemperatureC    *float64
	HumidityPct     *float64
	SoilMoisturePct *float64
	LightLux        *float64
	BatteryPct      *int16
}

// querier is satisfied by both the pool and a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

var _ querier = (*pgxpool.Pool)(nil)

const readingColumns = `measured_at, temperature_c, humidity_pct, soil_moisture_pct, light_lux, battery_pct`

func scanReading(row pgx.Row) (Reading, error) {
	var r Reading
	err := row.Scan(&r.MeasuredAt, &r.TemperatureC, &r.HumidityPct, &r.SoilMoisturePct, &r.LightLux, &r.BatteryPct)
	return r, err
}

func collectReadings(rows pgx.Rows) ([]Reading, error) {
	defer rows.Close()
	var out []Reading
	for rows.Next() {
		r, err := scanReading(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// insertReadings stores the readings of one plant in a single statement and returns the
// timestamps that were actually inserted. A reading whose (plant, measured_at) already
// exists is skipped: uploading the same sample twice is harmless.
func insertReadings(ctx context.Context, tx pgx.Tx, plantID uuid.UUID, readings []Reading, source int16, now time.Time) (map[time.Time]bool, error) {
	n := len(readings)
	at := make([]time.Time, n)
	temp, hum, soil, light := make([]*float64, n), make([]*float64, n), make([]*float64, n), make([]*float64, n)
	battery := make([]*int16, n)
	for i, r := range readings {
		at[i], temp[i], hum[i], soil[i], light[i], battery[i] = r.MeasuredAt, r.TemperatureC, r.HumidityPct, r.SoilMoisturePct, r.LightLux, r.BatteryPct
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO telemetry_readings (plant_id, measured_at, temperature_c, humidity_pct, soil_moisture_pct,
		                                light_lux, battery_pct, source, received_at)
		SELECT $1, u.m, u.t, u.h, u.s, u.l, u.b, $8, $9
		FROM unnest($2::timestamptz[], $3::float8[], $4::float8[], $5::float8[], $6::float8[], $7::smallint[])
		     AS u(m, t, h, s, l, b)
		ON CONFLICT (plant_id, measured_at) DO NOTHING
		RETURNING measured_at`,
		plantID, at, temp, hum, soil, light, battery, source, now)
	if err != nil {
		return nil, err
	}
	inserted, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return nil, err
	}
	set := make(map[time.Time]bool, len(inserted))
	for _, t := range inserted {
		set[t.UTC()] = true
	}
	return set, nil
}

// latestReading returns the newest reading of a plant, or nil when there is none.
func latestReading(ctx context.Context, q querier, plantID uuid.UUID) (*Reading, error) {
	r, err := scanReading(q.QueryRow(ctx,
		`SELECT `+readingColumns+` FROM telemetry_readings WHERE plant_id = $1 ORDER BY measured_at DESC LIMIT 1`, plantID))
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// listReadings returns readings newest first: older than before (when set) and newer than
// after (when set).
func listReadings(ctx context.Context, q querier, plantID uuid.UUID, before, after *time.Time, limit int32) ([]Reading, error) {
	rows, err := q.Query(ctx, `
		SELECT `+readingColumns+`
		FROM telemetry_readings
		WHERE plant_id = $1
		  AND ($2::timestamptz IS NULL OR measured_at < $2)
		  AND ($3::timestamptz IS NULL OR measured_at > $3)
		ORDER BY measured_at DESC
		LIMIT $4`, plantID, before, after, limit)
	if err != nil {
		return nil, err
	}
	return collectReadings(rows)
}

// readingsBetween returns the readings in [from, to], oldest first.
func readingsBetween(ctx context.Context, q querier, plantID uuid.UUID, from, to time.Time) ([]Reading, error) {
	rows, err := q.Query(ctx, `
		SELECT `+readingColumns+`
		FROM telemetry_readings
		WHERE plant_id = $1 AND measured_at >= $2 AND measured_at <= $3
		ORDER BY measured_at`, plantID, from, to)
	if err != nil {
		return nil, err
	}
	return collectReadings(rows)
}

// Aggregate is average, minimum and maximum of one metric; nil when no value was measured.
type Aggregate struct {
	Avg, Min, Max *float64
}

// Bucket is one point of a history chart.
type Bucket struct {
	Start        time.Time
	Samples      int32
	Temperature  Aggregate
	Humidity     Aggregate
	SoilMoisture Aggregate
}

const aggregateColumns = `count(*)::int,
	avg(temperature_c), min(temperature_c), max(temperature_c),
	avg(humidity_pct), min(humidity_pct), max(humidity_pct),
	avg(soil_moisture_pct), min(soil_moisture_pct), max(soil_moisture_pct)`

func (b *Bucket) aggregateTargets() []any {
	return []any{
		&b.Samples,
		&b.Temperature.Avg, &b.Temperature.Min, &b.Temperature.Max,
		&b.Humidity.Avg, &b.Humidity.Min, &b.Humidity.Max,
		&b.SoilMoisture.Avg, &b.SoilMoisture.Min, &b.SoilMoisture.Max,
	}
}

// Bucket units.
const (
	Unit10Min = "10min"
	UnitHour  = "hour"
	UnitDay   = "day"
)

// historyBuckets aggregates the readings in [from, to) into buckets. Hours and days are
// cut in the given time zone by PostgreSQL's three-argument date_trunc, which handles
// daylight-saving days (23 or 25 hours) and half-hour zones.
func historyBuckets(ctx context.Context, q querier, plantID uuid.UUID, unit, tz string, from, to time.Time) ([]Bucket, error) {
	rows, err := q.Query(ctx, `
		SELECT CASE $2::text
		         WHEN '10min' THEN date_bin('10 minutes', measured_at, TIMESTAMPTZ '2000-01-01 00:00:00+00')
		         WHEN 'hour'  THEN date_trunc('hour', measured_at, $3::text)
		         ELSE              date_trunc('day', measured_at, $3::text)
		       END AS bucket_start, `+aggregateColumns+`
		FROM telemetry_readings
		WHERE plant_id = $1 AND measured_at >= $4 AND measured_at < $5
		GROUP BY 1
		ORDER BY 1`, plantID, unit, tz, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Bucket
	for rows.Next() {
		var b Bucket
		if err := rows.Scan(append([]any{&b.Start}, b.aggregateTargets()...)...); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// historyStats aggregates the whole range [from, to).
func historyStats(ctx context.Context, q querier, plantID uuid.UUID, from, to time.Time) (Bucket, error) {
	b := Bucket{Start: from}
	err := q.QueryRow(ctx, `
		SELECT `+aggregateColumns+`
		FROM telemetry_readings
		WHERE plant_id = $1 AND measured_at >= $2 AND measured_at < $3`, plantID, from, to).Scan(b.aggregateTargets()...)
	return b, err
}
