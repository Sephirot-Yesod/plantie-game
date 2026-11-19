-- Plant types now come from plantie's catalogue (seed/species.json, built by
-- cmd/speciesimport) instead of the placeholder table of the first version.

-- +goose Up
ALTER TABLE plant_species
    -- generic (unknown type), a whole genus, or one species
    ADD COLUMN rank          text NOT NULL DEFAULT 'species' CHECK (rank IN ('generic', 'genus', 'species')),
    ADD COLUMN genus         text,
    ADD COLUMN common_name   text,                -- English; translated names live in i18n_messages
    ADD COLUMN water_needs   text NOT NULL DEFAULT 'medium' CHECK (water_needs IN ('low', 'medium', 'high')),
    ADD COLUMN confidence    text,                -- plantie's own rating of its numbers: low | medium | high
    -- Vapour pressure deficit in kPa: how plantie's data expresses air humidity. The rh_*
    -- columns are this band in percent at the middle of the ideal temperature range.
    ADD COLUMN vpd_min       float8,
    ADD COLUMN vpd_ideal_min float8,
    ADD COLUMN vpd_ideal_max float8,
    ADD COLUMN vpd_max       float8,
    ADD CONSTRAINT plant_species_vpd_check CHECK (
        (vpd_min IS NULL AND vpd_ideal_min IS NULL AND vpd_ideal_max IS NULL AND vpd_max IS NULL)
        OR (0 < vpd_min AND vpd_min < vpd_ideal_min AND vpd_ideal_min < vpd_ideal_max AND vpd_ideal_max < vpd_max));

-- The placeholder types go; a plant that used one falls back to the generic profile.
UPDATE plants SET species_key = 'generic'
 WHERE species_key IN (SELECT key FROM plant_species WHERE source = 'placeholder_v0' AND key <> 'generic');
DELETE FROM plant_species WHERE source = 'placeholder_v0' AND key <> 'generic';
-- The seed overwrites only rows of its own source, so hand the generic row over to it.
UPDATE plant_species SET rank = 'generic', source = 'plantie_catalog' WHERE key = 'generic';

ALTER TABLE plant_species DROP COLUMN category;

-- +goose Down
ALTER TABLE plant_species ADD COLUMN category text NOT NULL DEFAULT 'generic';
ALTER TABLE plant_species
    DROP CONSTRAINT plant_species_vpd_check,
    DROP COLUMN vpd_max, DROP COLUMN vpd_ideal_max, DROP COLUMN vpd_ideal_min, DROP COLUMN vpd_min,
    DROP COLUMN confidence, DROP COLUMN water_needs, DROP COLUMN common_name, DROP COLUMN genus, DROP COLUMN rank;
