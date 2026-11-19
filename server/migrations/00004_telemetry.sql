-- Sensor readings (PRD FR-2, FR-3): raw data kept at least 12 months, partitioned by month.

-- +goose Up
-- Readings belong to the plant, not to the device: when a monitor changes hands the new
-- owner starts with a new plant and can never see or overwrite the earlier owner's rows.
-- The primary key makes uploads idempotent (the same sample sent twice is ignored).
CREATE TABLE telemetry_readings (
    plant_id          uuid NOT NULL REFERENCES plants (id) ON DELETE CASCADE,
    measured_at       timestamptz(0) NOT NULL,
    temperature_c     float8,
    humidity_pct      float8,
    soil_moisture_pct float8,
    light_lux         float8,                      -- reserved: the first hardware has no light sensor
    battery_pct       smallint,
    source            smallint NOT NULL,           -- 1 = uploaded by the app for the device, 2 = sent by the device
    received_at       timestamptz(0) NOT NULL,
    PRIMARY KEY (plant_id, measured_at),
    CHECK (temperature_c IS NULL OR temperature_c BETWEEN -40 AND 85),
    CHECK (humidity_pct IS NULL OR humidity_pct BETWEEN 0 AND 100),
    CHECK (soil_moisture_pct IS NULL OR soil_moisture_pct BETWEEN 0 AND 100),
    CHECK (light_lux IS NULL OR light_lux >= 0),
    CHECK (battery_pct IS NULL OR battery_pct BETWEEN 0 AND 100),
    CHECK (num_nonnulls(temperature_c, humidity_pct, soil_moisture_pct) >= 1)
) PARTITION BY RANGE (measured_at);

-- Creates the monthly partitions (UTC months) covering [p_from, p_to]. Idempotent and safe
-- to call concurrently. Called by `server migrate up`, at start, by a daily sweep, and by
-- ingest when a row has no partition yet. There is deliberately no default partition.
-- +goose StatementBegin
CREATE FUNCTION ensure_telemetry_partitions(p_from timestamptz, p_to timestamptz) RETURNS int
    LANGUAGE plpgsql AS
$$
DECLARE
    m    date := date_trunc('month', p_from AT TIME ZONE 'UTC')::date;
    last date := date_trunc('month', p_to AT TIME ZONE 'UTC')::date;
    part text;
    made int  := 0;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtext('ensure_telemetry_partitions'));
    WHILE m <= last
        LOOP
            part := 'telemetry_readings_' || to_char(m, 'YYYY_MM');
            IF to_regclass(part) IS NULL THEN
                EXECUTE format(
                        'CREATE TABLE %I PARTITION OF telemetry_readings FOR VALUES FROM (%L) TO (%L)',
                        part,
                        (m::timestamp AT TIME ZONE 'UTC'),
                        ((m + interval '1 month')::timestamp AT TIME ZONE 'UTC'));
                made := made + 1;
            END IF;
            m := (m + interval '1 month')::date;
        END LOOP;
    RETURN made;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION ensure_telemetry_partitions(timestamptz, timestamptz);
DROP TABLE telemetry_readings;
