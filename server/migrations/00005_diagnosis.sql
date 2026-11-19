-- AI diagnosis reports and the monthly free allowance (PRD FR-4).

-- +goose Up
CREATE TABLE diagnoses (
    id              uuid PRIMARY KEY,
    user_id         uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    plant_id        uuid NOT NULL REFERENCES plants (id) ON DELETE CASCADE,
    idempotency_key text NOT NULL,                 -- a retried request returns the same report
    plant_name      text NOT NULL,                 -- as it was when the report was made
    species_key     text NOT NULL,
    score           smallint NOT NULL CHECK (score BETWEEN 0 AND 100),
    verdict         text NOT NULL,
    -- Language-neutral: message keys and parameters. Rendered in the reader's language when
    -- fetched. The expert section is always stored and shown only while the reader is VIP.
    report          jsonb NOT NULL,
    engine_version  text NOT NULL,
    charged         boolean NOT NULL,              -- counted against the free allowance
    quota_period    text,                          -- 'YYYY-MM' when charged
    created_at      timestamptz(0) NOT NULL
);
CREATE UNIQUE INDEX diagnoses_idempotency_key ON diagnoses (user_id, idempotency_key);
CREATE INDEX diagnoses_user_idx ON diagnoses (user_id, created_at DESC, id DESC);
CREATE INDEX diagnoses_plant_idx ON diagnoses (plant_id);

-- The allowance counter lives apart from the reports so that unbinding a device (which
-- removes the plant's reports) never resets it.
CREATE TABLE diagnosis_usage (
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    period     text NOT NULL CHECK (period ~ '^\d{4}-\d{2}$'),   -- calendar month in the user's timezone
    used       int NOT NULL CHECK (used >= 0),
    updated_at timestamptz(0) NOT NULL,
    PRIMARY KEY (user_id, period)
);

-- +goose Down
DROP TABLE diagnosis_usage;
DROP TABLE diagnoses;
