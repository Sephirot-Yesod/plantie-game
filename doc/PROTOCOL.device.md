# Device protocol: how the plantemoji monitor talks to the backend

For firmware and hardware, for whoever writes the app's Bluetooth layer, and for whoever
sets up AWS.

**The hardware works the same as in plantie** (its T5 / RootSnorkel sensor). This backend
takes in the same messages over the same route and binds devices the same way. The
reference is plantie's `doc/PROTOCOL.plantiemoji-device.md` and its
`server/app/services/aws_iot_telemetry_worker.py`; this document says what this backend does
with that protocol, and what it does not do yet (section 7).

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
| `AWS_IOT_TOPIC_PREFIX` | `plantie-dev` | First topic level; messages must come from `<prefix>/data/<device id>` |
| `AWS_IOT_TELEMETRY_MAX_AGE` | `72h` | Oldest `ts` accepted |
| `AWS_IOT_TELEMETRY_BACKFILL_MAX_AGE` | `168h` | Oldest `sampled_at` accepted inside a batch |
| `AWS_IOT_TELEMETRY_BATCH_MAX_RECORDS` | `24` | Samples per packet |
| `AWS_IOT_SQS_WAIT_TIME` / `_VISIBILITY_TIMEOUT` / `_MAX_MESSAGES` | `20s` / `180s` / `10` | Long polling |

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

The PRD lets the user choose an upload frequency of 10, 30 or 60 minutes. The setting is
stored (`report_interval_min` of the device) but **this hardware decides its rhythm itself**;
see the next section.

## 7. Not ported from plantie yet

plantie's server also talks **to** the monitor. None of this exists here yet, so with this
backend alone the monitor's screen is not driven and its local rules are not configured:

| In plantie | What it does | Needed for |
|---|---|---|
| Display message on `<prefix>/display/<device id>` (`t5.display.v1`), acknowledged on `…/display/ack/…` | Tells the monitor which emoji to show | The emoji on the device's own screen |
| Named shadow `<prefix>-risk-rules` | Gives the monitor its plant profile, risk rules and communication policy (including the low-power send interval) | Local risk detection, the 5-minute / hourly switch, and making the app's "upload frequency" setting take effect |
| Named shadows `<prefix>-plant-profile`, `<prefix>-display` | Plant conditions; the display state in battery mode | Battery-mode operation |
| AWS IoT Jobs | Firmware updates | OTA |
| The risk engine | Accumulated risk with memory instead of a per-reading band | The same emoji decisions as plantie |

plantie's protocol says that a monitor whose rules are "not ready" stays in `NORMAL_5M` and
makes no local decisions. What the firmware does when the shadow does not exist at all
should be confirmed with the firmware team before the first real device is connected.

## 8. The two HTTP upload paths

`POST /api/v1/devices/{device_id}/readings` (the owner's app uploads) and
`POST /api/v1/ingest/devices/{serial}/readings` (a device uploads with `X-Device-Key`) are
part of the API for hardware without its own cloud connection. **This hardware uses neither.**
They share the ingest service with the route above, so the rules for readings are the same.

## 9. Testing without hardware

A server built with developer tools (`make run`) has two endpoints that stand in for AWS:

| Endpoint | Body | Stands in for |
|---|---|---|
| `POST /dev/v1/iot/publish` | What the monitor publishes (section 2) | AWS IoT Core, the rule and the queue: the three rule fields are added, then the worker's code runs |
| `POST /dev/v1/iot/queue` | A complete queue message body | The queue only, for trying out messages the rule would never produce |

Both answer with what the worker would have done: `stored`, `nothing` (duplicates or no
values), `ignored` (no samples), `retry` (kept on the queue), `not_bound` (dropped) or
`invalid` with the reason. The simulator's Device Lab sends its readings this way by
default, and `make e2e` walks the acceptance journeys with it.
