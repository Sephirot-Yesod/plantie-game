-- Translations delivered by the backend (PRD FR-11) and a small key/value settings table.
--
-- Rules for every migration in this folder:
--   * timestamps are timestamptz(0): whole seconds, written by the application clock;
--   * no DEFAULT now() and no now() in queries (see internal/platform/clock);
--   * file names are zero-padded so sqlc reads them in order.

-- +goose Up
CREATE TABLE i18n_locales (
    code       text PRIMARY KEY CHECK (code ~ '^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$'),
    name       text    NOT NULL,                 -- the language's own name, e.g. "Deutsch"
    is_default boolean NOT NULL DEFAULT false,   -- exactly one row; its messages are the fallback
    enabled    boolean NOT NULL DEFAULT true,
    sort_order int     NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX i18n_locales_default_key ON i18n_locales (is_default) WHERE is_default;

-- English is structural: it is the fallback for missing keys and the default account language.
INSERT INTO i18n_locales (code, name, is_default, sort_order) VALUES ('en', 'English', true, 0);

CREATE TABLE i18n_messages (
    locale     text NOT NULL REFERENCES i18n_locales (code) ON DELETE CASCADE,
    -- Keys starting with "srv." are server-side text (errors, statuses, reports, e-mail)
    -- and are never part of a client bundle.
    key        text NOT NULL CHECK (key ~ '^[a-z0-9_.]{1,80}$'),
    value      text NOT NULL,
    -- 'seed' rows are replaced by `server seed`; 'admin' rows (edited by operations) never are.
    source     text NOT NULL DEFAULT 'seed' CHECK (source IN ('seed', 'admin')),
    updated_at timestamptz(0) NOT NULL,
    PRIMARY KEY (locale, key)
);

CREATE TABLE settings (
    key        text PRIMARY KEY,
    value      jsonb NOT NULL,
    updated_at timestamptz(0) NOT NULL
);

-- +goose Down
DROP TABLE settings;
DROP TABLE i18n_messages;
DROP TABLE i18n_locales;
