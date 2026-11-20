# Device protocol: how the plantemoji monitor talks to the backend

For firmware and hardware, for whoever writes the app's Bluetooth layer, and for whoever
sets up AWS.

**The hardware works the same as in plantie** (its T5 / RootSnorkel sensor). This backend
takes in the same messages over the same route and binds devices the same way. The
reference is plantie's `doc/PROTOCOL.plantiemoji-device.md` and its
`server/app/services/aws_iot_telemetry_worker.py`; this document says what this backend does
with that protocol, and what it does not do yet (section 8).

## 1. The route

```
monitor ──MQTT/TLS──▶ AWS IoT Core ──IoT rule──▶ SQS queue ──▶ this server ──▶ readings
          <prefix>/data/<device id>   adds 3 fields            queue worker
```

- The monitor has Wi-Fi and its own AWS IoT certificate (AWS IoT Fleet Provisioning, as in
  plantie). Its **device id** is its Thing name and its MQTT client id, for example
  `Plantiemoji-000042`. The AWS IoT policy lets a certificate publish only on its own topic.
- The app sets the monitor up over Bluetooth (Wi-Fi credentials) and learns the device id
  there. **The phone never relays readings.**
- The IoT rule copies each message to the queue and adds where it came from:
  `topic_device_id` (third topic level), `mqtt_topic` and `mqtt_client_id`. For example:
  `SELECT *, topic(3) AS topic_device_id, topic() AS mqtt_topic, clientid() AS mqtt_client_id FROM '<prefix>/data/+'`.
- The queue needs a dead-letter queue (plantie uses a maximum receive count of 5): a message
  this server refuses is left on the queue on purpose and ends up there. **The worker checks
  this when it starts and the server refuses to start without it**, as plantie's does. It
  also checks that the count leaves room for the samples it keeps waiting (section 4): with
  the defaults (ten minutes, a visibility timeout of 180 s) that takes five deliveries.
- The server's role needs `sqs:ReceiveMessage`, `sqs:DeleteMessage` and
  `sqs:GetQueueAttributes` on the queue.

Settings (same names as in the plantie server):

| Setting | Default | Meaning |
|---|---|---|
| `AWS_IOT_TELEMETRY_WORKER_ENABLED` | `false` | Run the queue worker in this process |
| `AWS_REGION`, `AWS_IOT_TELEMETRY_QUEUE_URL` | – | Where the queue is. Credentials come from the usual AWS sources (task or instance role). |
| `AWS_IOT_TOPIC_PREFIX` | `plantemoji-dev` | First topic level; messages must come from `<prefix>/data/<device id>` |
| `AWS_IOT_TELEMETRY_MAX_AGE` | `72h` | Oldest `ts` accepted |
| `AWS_IOT_TELEMETRY_BACKFILL_MAX_AGE` | `168h` | Oldest `sampled_at` accepted inside a batch |
| `AWS_IOT_TELEMETRY_BATCH_MAX_RECORDS` | `24` | Samples per packet |
| `AWS_IOT_SQS_WAIT_TIME` / `_VISIBILITY_TIMEOUT` / `_MAX_MESSAGES` | `20s` / `180s` / `10` | Long polling |

**One prefix, one backend.** A topic prefix is an environment of its own: its monitors, its
IoT rules, its queues. plantie's are `plantie-dev` and `plantie-prod`. This server must never
be pointed at a prefix that another backend serves: the two would each take part of the
readings from a shared queue, and both would write to the monitors' screens (section 7).

## 2. Messages the monitor sends

All are JSON objects with `id` (the device id), `type` and `ts` (Unix seconds, a whole
number). Unknown fields are ignored, so firmware can add fields without breaking anything.

### `telemetry_batch`: samples, each with its own time

The format of current firmware. The monitor samples every five minutes and sends either
every five minutes (`NORMAL_5M`, one sample) or once an hour (`ECO_60M`, twelve samples); it
decides between the two by itself.

```json
{
  "id": "Plantiemoji-000042", "type": "telemetry_batch", "ts": 1715763600,
  "boot_id": "b7f3a1", "packet_id": "b7f3a1-000041", "packet_seq": 41,
  "communication_mode": "ECO_60M", "power_mode": "active",
  "battery": 95, "hardware_version": "T5-1.2", "software_version": "2.3.0",
  "records": [
    { "sample_seq": 481, "sampled_at": 1715763300,
      "params": { "temperature": 25.3, "humidity": 65.2, "light": 1200.5,
                  "soil": { "humidity": 45.0, "temperature": 22.1, "ec": 1.2, "ph": 6.8 } },
      "quality": { "temperature": "ok", "humidity": "ok", "light": "ok", "soil": "ok" } }
  ]
}
```

| Field | Rule | Used for |
|---|---|---|
| `ts` | Unix seconds; not in the future (five minutes of clock difference are tolerated), not older than 72 h | Checking only |
| `boot_id`, `packet_id` | Required, printable ASCII (up to 64 / 100 characters) | Checking only |
| `packet_seq` | Whole number, 0 or more | Checking only |
| `communication_mode` | `NORMAL_5M` or `ECO_60M` | Shown as the monitor's reporting rhythm (5 or 60 minutes) |
| `battery` | −1 to 100; −1 means unknown | Battery level in the app |
| `software_version`, `hardware_version` | Non-empty text | Firmware version and model in the app |
| `records` | 1 to 24, in time order | The readings |
| `records[].sample_seq` | Whole number that increases within the packet (gaps are fine) | Checking only |
| `records[].sampled_at` | Unix seconds, not later than `ts`, increasing, not older than 7 days | The reading's time |
| `records[].params.temperature` | °C | Temperature |
| `records[].params.humidity` | % relative humidity | Air humidity |
| `records[].params.light` | lux | Stored with the reading |
| `records[].params.soil.humidity` | % | **Soil moisture, stored as sent** (nothing is derived from `ec` / `ph`) |
| `records[].quality` | Per channel `ok`, `read_failed`, `out_of_range` or `not_installed` | A channel that is not `ok` is not a measurement |

Other fields of plantie's protocol (`sub_device`, `mode_change`, `risk_snapshot`,
`lost_ranges`, the three `*_version` fields, `pressure`, the other `soil.*` values,
`elapsed_ms`) are accepted and not used yet.

### `telemetry`: one sample taken at `ts`

The older format, still accepted: the same `params` at the top level, no `boot_id` or
`communication_mode` (a message carrying those batch fields is refused, as in plantie).

### `state_sync`: no samples

Sent at start-up, on a mode change and when a watch period ends (`reason`: `startup`,
`mode_change`, `watch_expired`). It needs `boot_id` and `communication_mode`. For this
backend it means "the monitor is on and connected", which matters for binding (section 5).

### `event`

Accepted and ignored.

### Values

- **−1 means unknown** and is treated as not measured. **−999 is refused** (the placeholder
  of older firmware; plantie refuses it too, so that such firmware is noticed).
- A value no sensor can give (temperature outside −40 to 85 °C, humidity or soil moisture
  outside 0 to 100 %, light outside 0 to 300,000 lux) is treated as not measured.
- A sample in which temperature, humidity and soil moisture are all not measured is not stored.

## 3. What is refused

A message is refused as a whole, and left to the dead-letter queue, when:

- it is not a JSON object, or `id`, `ts`, `type` or one of the three rule fields is missing;
- the device id is not the same in the topic, in `topic_device_id`, in `mqtt_client_id` and
  in `id`, or the topic is not `<prefix>/data/<device id>` for the configured prefix;
- the device id is not 4 to 64 letters, digits, `-` or `_` (plantie's ids fit);
- `ts` or a `sampled_at` breaks the rules in the table above;
- a known field has the wrong type or range (`battery` 255, a number as text, an unknown
  `quality` value, more than 24 records, …).

The reason is logged with the queue message id; it names fields, never values.

## 4. What the server does with a valid message

1. **Registers the device** on its first message. Only a monitor provisioned in AWS IoT can
   publish on its own topic, so its first message is taken as proof that it exists (plantie
   registers devices the same way). There is no separate import of serial numbers.
2. **Records the contact** (time of the last valid message of any type).
3. **Stores the samples as readings** if the device has an owner. A reading is identified by
   plant and sample time, so a packet delivered twice stores nothing twice.
4. If **nobody owns the device**: a sample taken in the last ten minutes is kept waiting
   (the message stays on the queue and comes back after the visibility timeout), because the
   owner may be binding the device right now; anything older is dropped.

What the owner gets from before the binding: the samples of the last ten minutes
(`DEVICE_PREBIND_GRACE`), and only from a time when the device belonged to nobody. A new
owner never receives what the monitor measured in the previous owner's home.

## 5. Binding

`POST /api/v1/devices {"serial": "<device id>"}`, as the signed-in user.

The hardware carries no secret that an app could read while pairing, so a monitor is bound
by its id, first come first served, exactly as in plantie. Because the ids are sequential
and can be guessed, three rules apply:

| Rule | Answer when it fails |
|---|---|
| The device must be known, that is, it has reported at least once | `403 bind_proof_invalid` |
| It must have reported within the last two hours (`DEVICE_BIND_SEEN_WITHIN`): a unit in its box, or one that is switched off, cannot be taken | `409 device_not_seen` |
| It must not belong to another account | `409 device_bound_elsewhere` |

Attempts are limited to 20 an hour per account and 10 an hour per device id.

**What remains open:** a monitor that is switched on, connected and bound to nobody (between
its first start and its owner's bind, or after an unbind) can be bound by anyone who guesses
its id in that time. plantie has the same gap. Closing it needs something from the firmware,
for example a code shown on the device or sent over Bluetooth and echoed in its next
message. The server side for a pairing secret exists (`DEVICE_BIND_PROOF=claim_code`: the
app sends a `claim_code` the device revealed, checked against a hash in the registry).

For the app, the order is: set up Wi-Fi over Bluetooth → wait until the monitor is
connected (it sends `state_sync` with `reason: "startup"`) → bind. If the bind answers
`device_not_seen`, the monitor has not reached the cloud yet: check Wi-Fi and try again.

## 6. What the app shows

| Shown | Source |
|---|---|
| Online / offline | Offline when no new reading arrived for two hours (in `ECO_60M` the monitor sends hourly) |
| Battery | `battery` of the latest message (−1 leaves the last known value) |
| Firmware version, model | `software_version`, `hardware_version` |
| Reporting rhythm | 5 or 60 minutes, from `communication_mode` |
| Signal strength | Not part of this protocol: shown as unknown |
| Emoji status and gauge labels | Latest reading against the plant type's ranges |
| The face on the monitor | The same emoji status, sent to the monitor (section 7); `display` of the device in the API |

The PRD lets the user choose an upload frequency of 10, 30 or 60 minutes. The setting is
stored (`report_interval_min` of the device) but **this hardware decides its rhythm itself**;
see the next section.

## 7. What the server sends to the monitor: its face

The monitor carries a small detachable screen, the **face** (plantie's "Plantiemoji", the
`sub_device` of its messages). What the face shows is decided by the server and is the
plant's emoji status, the same one the app shows. Formats and rules are plantie's
(`display_mqtt_service.py`, `display_ack_worker.py`, `battery_display_shadow.py`), so the
same firmware works; how the emoji is chosen is this backend's own (section 8).

### 7.1 What the server learns from each reading message

| In the message | Meaning |
|---|---|
| `sub_device.id` | The face that is attached: 1 to 100 printable ASCII characters without spaces. Absent or `""`: no face. `mac`, `battery` and `software_version` of the face are checked and not used. |
| `power_mode` | `active`: plugged in, the monitor stays connected and takes commands. `battery`: it sleeps between reports. Absent counts as `battery`, as with plantie. |

- The server keeps, per monitor, the face it carries and an **epoch**: an id that is renewed
  whenever another face is attached. Per face it keeps what the face should show and a
  **revision** that goes up when that changes (another emoji, or the face now sits on
  another monitor or shows another plant). Epoch and revision together name a command.
- A face can be moved to another monitor, even one of another account. Only the screen
  moves: the monitor that had it has none from then on.
- Messages are ordered by their `ts`. One that arrives late changes nothing, so it cannot
  bring back a face that has since been taken off or moved.
- The emoji is worked out **after every reading message that carries a usable value**, from
  the plant's newest reading. It is one of `happy`, `doze_off`, `hibernation` (nothing wrong;
  by the hour where the owner lives), `thirsty`, `drowned`, `cold`, `frozen`, `hot`, `dry`,
  `stuffy`. A message without a usable value leaves the face as it is.
- Only a monitor that someone owns has a face to drive. When it is unbound, what was
  worked out for the previous owner's plant is neither shown in the API nor sent again, and
  the next owner starts from nothing. Revisions go on counting, so the monitor cannot take a
  new command for one it has already shown. (There is no "clear the screen" command in this
  protocol: the face keeps its last picture until the next command.)

### 7.2 A monitor that is plugged in: display message and acknowledgement

```
this server ──publish──▶ AWS IoT Core ──MQTT──▶ monitor ──Bluetooth──▶ face
              <prefix>/display/<device id>
this server ◀── SQS queue ◀──IoT rule── AWS IoT Core ◀──MQTT── monitor
                                <prefix>/display/ack/<device id>
```

The server publishes with QoS 1 and without the retain flag:

```json
{
  "schema_version": "t5.display.v1",
  "type": "display",
  "device_id": "Plantiemoji-000042",
  "binding_epoch": "0193a1f2-7c1e-7a0b-9d2e-5a1b2c3d4e5f",
  "revision": 7,
  "sub_device_id": "PE-1B5F244A",
  "emoji": "thirsty",
  "ble_command": "emoji-thirsty.gif",
  "created_at": 1795168800
}
```

`ble_command` is what the monitor writes to the face. Because nothing is retained, a
monitor that was away has missed what was sent meanwhile; so **every reading message from a
plugged-in monitor gets the current command sent again**, changed or not, and the monitor
ignores an epoch and revision it has already shown.

The monitor answers on its acknowledgement topic. A second IoT rule copies these messages to
a queue of their own and adds the same three fields as for readings, with the device id at
the fourth topic level:
`SELECT *, topic(4) AS topic_device_id, topic() AS mqtt_topic, clientid() AS mqtt_client_id FROM '<prefix>/display/ack/+'`.

```json
{
  "schema_version": "t5.display-ack.v1",
  "type": "display_ack",
  "id": "Plantiemoji-000042",
  "binding_epoch": "0193a1f2-7c1e-7a0b-9d2e-5a1b2c3d4e5f",
  "revision": 7,
  "sub_device_id": "PE-1B5F244A",
  "status": "gatt_written",
  "ts": 1795168803,
  "error_code": null
}
```

- `status` is `gatt_written` (written to the face over Bluetooth) or `failed`. `error_code`
  must be present: `null` with `gatt_written`, an upper-case code such as `BLE_TIMEOUT`
  with `failed`.
- The acknowledgement is checked as strictly as plantie checks it: a field that is not
  listed here is an error, and topic, rule fields and `id` must name the same device. What
  is refused stays on the queue for its dead-letter queue, which the server insists on.
- That AWS IoT took the message proves nothing about the screen. A delivery **succeeds only
  with the acknowledgement**. Without one within 60 seconds the command is published again,
  three times in all; then the delivery counts as failed until the monitor's next report
  starts a new one. A publish that fails is tried again after 60 seconds.
- An acknowledgement of an older command, or from an earlier epoch, is ignored. Two
  different answers to the same command are refused.

### 7.3 A monitor on battery: the display shadow

A sleeping monitor cannot be sent anything. When it wakes up it reports, then reads the
**named shadow `<prefix>-display`** of its own thing, and writes back what it did.

`state.desired.display`, written by the server:

```json
{
  "schema_version": "t5.display-shadow.v1",
  "revision": 12,
  "device_id": "Plantiemoji-000042",
  "binding_id": "0193a1f2-6f00-7c44-8a10-0c2d3e4f5a6b",
  "binding_epoch": "0193a1f2-7c1e-7a0b-9d2e-5a1b2c3d4e5f",
  "sub_device_id": "PE-1B5F244A",
  "status": "ready",
  "emoji": "thirsty",
  "ble_command": "emoji-thirsty.gif",
  "source_ts": 1795168800,
  "evaluated_ts": 1795168800,
  "evaluation_id": "0193a1f2-8d10-7e21-b3c4-d5e6f7a8b9c0",
  "result_kind": "calculated"
}
```

| `status` | Meaning | Fields that are set |
|---|---|---|
| `inactive` | Nothing to show: nobody owns the monitor, it reports no face, or it is plugged in (then section 7.2 applies) | `binding_id` if it has an owner |
| `awaiting_result` | There is a face, but the monitor has not reported since it was bound | + `binding_epoch`, `sub_device_id` |
| `unavailable` | The last report was looked at, and there is no emoji to show | + `evaluated_ts`, `evaluation_id` |
| `ready` | Show `emoji` | all |

- `evaluated_ts` is the `ts` of the report the document answers, so a monitor that has just
  reported can tell the answer to that report from an older document. `result_kind` is
  `calculated`, or `retained` when the last report had no usable value and the face keeps
  the emoji from `source_ts`.
- `revision` goes up whenever the document changes, which is after every report.
- A field without a value is written as `null`, which removes it from the shadow.

The monitor's answer, in `state.reported`:

```json
{
  "display": { "…": "the complete desired.display it acted on" },
  "apply_result": {
    "revision": 12,
    "device_id": "Plantiemoji-000042",
    "binding_id": "0193a1f2-6f00-7c44-8a10-0c2d3e4f5a6b",
    "binding_epoch": "0193a1f2-7c1e-7a0b-9d2e-5a1b2c3d4e5f",
    "sub_device_id": "PE-1B5F244A",
    "evaluated_ts": 1795168800,
    "status": "written",
    "error_code": ""
  }
}
```

- `apply_result.status` is `written` (for a `ready` document), `inactive` (confirming any
  other document) or `failed` with a short lower-case `error_code` such as `ble_timeout`.
- The six identifying fields must repeat the document's. **A shadow merges what is written
  into what is there**, so the monitor writes `null` for every field the document does not
  have: otherwise an emoji from an earlier answer stays in `reported.display` and the
  answer does not match.
- The server looks for the answer every 30 seconds for up to 24 hours, then records the
  document as unconfirmed. A monitor on battery answers after its next report, which is up
  to an hour away.
- The server writes `desired` only against the shadow's version, never over a document
  with a higher `revision` than its own (that would mean two servers share the shadow, or a
  restored database), and creates a missing shadow with a neutral `reported.bootstrap`.

### 7.4 The app

`display` of a device in the API (`GET /devices`, `GET /home`) is the current command:
`face_id`, `epoch`, `revision`, `code`, `ble_command`, `power_mode`. An app near a monitor on
battery can write `ble_command` to the face over Bluetooth itself, once per epoch and
revision, as plantie's app does. It is absent when there is nothing to show.

### 7.5 Settings

Nothing is sent to monitors unless switched on. Names are plantie's where it has them.

| Setting | Default | Meaning |
|---|---|---|
| `IOT_LINK` | `aws` | `aws`: AWS IoT's data endpoint. `simulated`: the developer tools' stand-in (section 10); refused without them |
| `AWS_IOT_DATA_ENDPOINT` | – | The account's `…-ats.iot.<region>.amazonaws.com` data endpoint |
| `AWS_IOT_DISPLAY_MQTT_PUBLISHER_ENABLED` | `false` | Send display messages to monitors that are plugged in |
| `AWS_IOT_DISPLAY_ACK_WORKER_ENABLED`, `AWS_IOT_DISPLAY_ACK_QUEUE_URL` | `false`, – | Read the acknowledgement queue in this process |
| `AWS_IOT_DISPLAY_ACK_TIMEOUT` / `AWS_IOT_DISPLAY_MQTT_RETRY` / `_MAX_ATTEMPTS` | `60s` / `60s` / `3` | Waiting for the monitor, pause after a failed publish, publishes per command |
| `AWS_IOT_BATTERY_DISPLAY_SHADOW_ENABLED` | `false` | Keep the display shadow for monitors on battery |
| `AWS_IOT_BATTERY_DISPLAY_SHADOW_SCOPE`, `_DEVICE_IDS` | `allowlist`, – | `allowlist`: only the listed device ids (a careful start, as plantie does it). `environment`: every monitor |
| `AWS_IOT_BATTERY_DISPLAY_SHADOW_CONFIRM` / `_CONFIRM_TIMEOUT` | `30s` / `24h` | How often and for how long to look for the monitor's answer |

The server's role needs `iot:Publish` on `topic/<prefix>/display/*`, `iot:GetThingShadow` and
`iot:UpdateThingShadow` on `thing/*/<prefix>-display`, and the three SQS permissions of
section 1 on the acknowledgement queue. The monitor's policy must let it subscribe to its
display topic, publish on its acknowledgement topic and use its own shadow.

Several processes may run the senders at once; each delivery and each shadow is handled by
one of them. Run the acknowledgement worker in at least one process whenever display
messages are switched on: without it every command is published three times and then
recorded as unacknowledged, although the monitor showed it.

## 8. Not ported from plantie yet

| In plantie | What it does | Why it is not here |
|---|---|---|
| The risk engine | Accumulated risk with memory (reminder, warning, watch) instead of one reading against a band | A large piece of its own, and it changes how the app's status behaves as well. The emoji here comes from this backend's simpler rule: the newest reading against the plant type's ranges. The message formats do not depend on which rule chose the emoji. |
| Named shadow `<prefix>-risk-rules` | Gives the monitor its plant profile, risk thresholds and communication policy | Its content is the risk engine's. Without it the monitor makes no local decisions and reports every five minutes (`NORMAL_5M`), so the hourly low-power rhythm is never used and the app's "upload frequency" setting has no effect. |
| Named shadow `<prefix>-plant-profile` | The plant's ranges for temperature, air humidity, light and soil moisture | Needs light ranges in lux for every plant type. plantie's data has light as DLI and PPFD, which the import does not take over yet. |
| AWS IoT Jobs | Firmware updates | Needs a place for firmware files and someone who releases them (an admin function). `firmware_update_available` stays `false`. |
| `pack` in the display message | Emoji skins | No skins in this product |
| Display events reported by the app | Records that the app wrote to a face over Bluetooth | The app can write (section 7.4), but has nowhere to report it |

What the firmware does when the risk-rules and plant-profile shadows do not exist at all
should be confirmed with the firmware team before the first real device is connected. This
backend has been tested against the formats above with a stand-in for AWS IoT and with the
AWS SDK against a fake endpoint, **not against AWS itself or a real monitor**.

## 9. The two HTTP upload paths

`POST /api/v1/devices/{device_id}/readings` (the owner's app uploads) and
`POST /api/v1/ingest/devices/{serial}/readings` (a device uploads with `X-Device-Key`) are
part of the API for hardware without its own cloud connection. **This hardware uses neither.**
They share the ingest service with the route above, so the rules for readings are the same.
A device on these paths says nothing about a face, so none is driven for it.

## 10. Testing without hardware

A server built with developer tools (`make run`) has endpoints that stand in for AWS in both
directions.

**From the monitor:**

| Endpoint | Body | Stands in for |
|---|---|---|
| `POST /dev/v1/iot/publish` | What the monitor publishes (section 2) | AWS IoT Core, the rule and the queue: the three rule fields are added, then the worker's code runs |
| `POST /dev/v1/iot/queue` | A complete queue message body | The queue only, for trying out messages the rule would never produce |

Both answer with what the worker would have done: `stored`, `nothing` (duplicates or no
values), `ignored` (no samples), `retry` (kept on the queue), `not_bound` (dropped) or
`invalid` with the reason.

**To the monitor** (with `IOT_LINK=simulated`, the local default): the server publishes and
writes shadows into a stand-in for AWS IoT inside its own process, with the merge and
version rules of real shadows, and the caller plays the monitor:

| Endpoint | Body | Stands in for |
|---|---|---|
| `GET /dev/v1/iot/monitors/{serial}?after=<seq>` | – | The monitor's view: display messages published to it, its display shadow, and where the server's delivery and shadow stand |
| `POST /dev/v1/iot/display-ack` | What the monitor publishes on its acknowledgement topic (section 7.2) | The second IoT rule and its queue; answers `succeeded`, `failed`, `duplicate`, `ignored`, `retry` or `invalid` |
| `POST /dev/v1/iot/monitors/{serial}/shadow` | `{"reported": {…}}` | The monitor writing to its display shadow (section 7.3) |

The simulator's Device Lab reports this way by default and gives every virtual monitor a
face: it draws what the monitor wrote to it, lets you unplug the monitor, swap or remove
the face, and make the monitor fail or stay silent. `make e2e` walks the acceptance
journeys on the same endpoints.
