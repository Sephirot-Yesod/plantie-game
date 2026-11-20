-- The monitor carries a small detachable screen, the face (plantie's "Plantiemoji", the
-- sub_device of the device protocol). The server decides what the face shows and gets it
-- there in one of three ways: a message to a monitor that is plugged in, a shadow document
-- that a battery-powered monitor reads when it wakes up, or the app writing it over
-- Bluetooth. See doc/PROTOCOL.device.md, section 7.

-- +goose Up

-- Which face a monitor carries and how it is powered, as its latest message said.
CREATE TABLE device_faces (
    device_id     uuid PRIMARY KEY REFERENCES devices (id) ON DELETE CASCADE,
    -- NULL: no face is attached. A face sits on one monitor at a time.
    face_id       text UNIQUE CHECK (face_id ~ '^[\x21-\x7E]{1,100}$'),
    -- Renewed whenever another face is attached. Acknowledgements name the epoch, so one
    -- that belongs to an earlier attachment can be told apart.
    epoch         uuid NOT NULL,
    power_mode    text NOT NULL CHECK (power_mode IN ('active', 'battery')),
    -- "ts" of the message that said so. An older message arriving late changes nothing.
    reported_at   timestamptz(0) NOT NULL,
    -- Names the evaluation that followed that message (the battery shadow hands it back),
    -- and the binding it was made under.
    evaluation_id uuid NOT NULL,
    binding_id    uuid REFERENCES device_bindings (id) ON DELETE SET NULL,
    updated_at    timestamptz(0) NOT NULL
);

-- What a face should show: one row per face, overwritten. The row outlives bindings so
-- that its revision never starts again: the monitor tells commands apart by epoch and
-- revision.
CREATE TABLE face_displays (
    face_id    text PRIMARY KEY CHECK (face_id ~ '^[\x21-\x7E]{1,100}$'),
    device_id  uuid NOT NULL REFERENCES devices (id) ON DELETE CASCADE,
    -- NULL once the binding it was computed for has ended: nothing is shown or sent then.
    binding_id uuid REFERENCES device_bindings (id) ON DELETE SET NULL,
    plant_id   uuid REFERENCES plants (id) ON DELETE SET NULL,
    epoch      uuid NOT NULL,
    emoji      text NOT NULL CHECK (emoji ~ '^[a-z_]{1,40}$'),   -- a status code, e.g. thirsty
    severity   text NOT NULL,
    -- Goes up when the command changes: another emoji, monitor, plant, binding or epoch.
    revision   bigint NOT NULL CHECK (revision >= 1),
    source_at  timestamptz(0) NOT NULL,    -- "ts" of the message it was last computed for
    created_at timestamptz(0) NOT NULL,
    updated_at timestamptz(0) NOT NULL
);
CREATE INDEX face_displays_device_idx ON face_displays (device_id);

-- Getting the current command to a monitor that is plugged in: one row per monitor.
CREATE TABLE display_deliveries (
    device_id       uuid PRIMARY KEY REFERENCES devices (id) ON DELETE CASCADE,
    generation      bigint NOT NULL,           -- goes up with every request to deliver
    status          text NOT NULL CHECK (status IN ('pending', 'sending', 'waiting_ack', 'succeeded', 'failed')),
    attempts        int NOT NULL DEFAULT 0,
    -- pending: when it may be sent; waiting_ack: when waiting for the monitor ends.
    next_attempt_at timestamptz(0),
    locked_at       timestamptz(0),            -- sending: since when
    -- What was published last, to match the monitor's acknowledgement against.
    sent_generation bigint,
    sent_epoch      uuid,
    sent_revision   bigint,
    sent_face_id    text,
    published_at    timestamptz(0),
    acked_at        timestamptz(0),
    ack_status      text,
    last_error      text,
    updated_at      timestamptz(0) NOT NULL
);
CREATE INDEX display_deliveries_due_idx ON display_deliveries (next_attempt_at)
    WHERE status IN ('pending', 'sending', 'waiting_ack');

-- The shadow document a battery-powered monitor reads its face from, and whether the
-- monitor confirmed it: one row per monitor.
CREATE TABLE display_shadows (
    device_id          uuid PRIMARY KEY REFERENCES devices (id) ON DELETE CASCADE,
    generation         bigint NOT NULL DEFAULT 0,  -- goes up with every request to look again
    revision           bigint NOT NULL,            -- goes up when the document changes
    payload            jsonb NOT NULL,
    status             text NOT NULL CHECK (status IN ('pending', 'cloud_saved', 'device_written', 'device_inactive',
                                                      'device_failed', 'unconfirmed')),
    next_attempt_at    timestamptz(0),             -- NULL: nothing left to do
    locked_at          timestamptz(0),
    published_at       timestamptz(0),
    published_revision bigint,
    confirmed_at       timestamptz(0),
    device_result      jsonb,
    last_error         text,
    updated_at         timestamptz(0) NOT NULL
);
CREATE INDEX display_shadows_due_idx ON display_shadows (next_attempt_at) WHERE next_attempt_at IS NOT NULL;

-- +goose Down
DROP TABLE display_shadows;
DROP TABLE display_deliveries;
DROP TABLE face_displays;
DROP TABLE device_faces;
