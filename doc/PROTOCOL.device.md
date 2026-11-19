# Device protocol: what the plantemoji monitor has to do

For the hardware and firmware team, and for whoever writes the app's Bluetooth layer.
Request and response shapes are in [`server/api/openapi.yaml`](../server/api/openapi.yaml)
(`ReadingsUpload`, `ReadingsUploadResult`); this document describes the rules around them.

Two questions are still open with hardware (see "Open points"). The backend is built so
that either answer works without a redesign.

## 1. The two upload paths

The PRD says the monitor connects by Bluetooth Low Energy. Whether it also has its own
network connection is not decided, so the backend offers both ways into the same ingest
service, and a monitor may use either or both:

| Path | Endpoint | Who authenticates | When |
|---|---|---|---|
| App as gateway | `POST /api/v1/devices/{device_id}/readings` | The signed-in owner (`Authorization: Bearer`) | Bluetooth-only monitor: the app reads the buffered samples and uploads them |
| Device direct | `POST /api/v1/ingest/devices/{serial}/readings` | The monitor (`X-Device-Key`) | Monitor with Wi-Fi or a hub |

Body and answer are the same on both. A sample that arrives through both paths is stored
once. (MQTT through AWS IoT, as the existing T5 sensor uses, can be added later as a third
adapter in front of the same service.)

```json
{
  "readings": [
    { "measured_at": "2026-11-19T08:00:00Z", "temperature_c": 24.1, "humidity_pct": 45.0, "soil_moisture_pct": 38.0, "battery_pct": 86 }
  ],
  "device": { "battery_pct": 86, "rssi_dbm": -58, "firmware_version": "2.1.4", "report_interval_min": 10 }
}
```

```json
{ "accepted": 1, "duplicates": 0, "rejected": [], "desired": { "report_interval_min": 10 }, "server_time": "2026-11-19T08:00:03Z" }
```

## 2. Rules for readings

| Rule | Detail |
|---|---|
| Timestamp | `measured_at` is when the sample was taken, RFC 3339 with an offset. Stored with whole-second precision. |
| Identity | A sample is identified by the monitor and `measured_at`. Sending it again is harmless (`duplicates`). Two different samples in the same second cannot both be stored. |
| Values | `temperature_c` (−40 to 85), `humidity_pct` (0 to 100), `soil_moisture_pct` (0 to 100). At least one must be present; leave out what was not measured (an explicit `null` means the same). Do **not** send sentinel values such as −1 or −999: a value outside the range rejects that reading. |
| Optional | `light_lux` (kept for hardware with a light sensor), `battery_pct` (0 to 100; anything else is ignored, not rejected). |
| Batch size | At most 500 readings per request, and at most 1 MB per request body. |
| Device report | Never costs a reading: `device.battery_pct` outside 0 to 100 (a firmware's "unknown" 255), `device.rssi_dbm` outside −127 to 20 (Bluetooth's "not available" 127) and `device.report_interval_min` outside 1 to 1440 are ignored. `device.firmware_version` must be printable ASCII of at most 40 characters; anything else refuses the request (`422`), so leave it out when unknown. |
| Clock | Readings more than 5 minutes ahead of the server are rejected (`in_future`); use `server_time` from any answer to correct the monitor's clock. Readings older than 30 days are rejected (`too_old`). |
| Ownership | Readings sampled before the current owner bound the monitor are rejected (`before_binding`): they belong to nobody here. Firmware should clear its buffer when it is unbound or re-paired. |
| Per reading | Every reading is judged on its own. `rejected` lists `{index, reason}`; the rest of the batch is stored. A rejected reading will be rejected again, so drop it instead of retrying. |

Recommended behaviour: sample at the reporting interval, keep at least 24 hours of samples
with timestamps, upload oldest-first when a connection exists, delete a sample from the
buffer once it was `accepted` or counted in `duplicates`.

## 3. Reporting interval

The owner chooses 10, 30 or 60 minutes in the app (PRD FR-2, FR-5). The choice is stored
with the binding and returned in **every** upload answer as `desired.report_interval_min`.
The uploader (app or monitor) applies it. The monitor reports what it actually uses in
`device.report_interval_min`; the app shows both.

## 4. Online and offline

A monitor is **online** while new readings keep arriving: the server marks it offline when
no new reading was accepted for two hours (PRD FR-2), whichever path they come by. An
upload without new readings updates battery, signal and firmware but does not count as a
sign of life. While offline the app shows the last values with an offline indicator and
diagnoses are refused.

## 5. Binding: identity and proof of possession

Each monitor needs, from the factory:

| Item | Purpose | Where it lives |
|---|---|---|
| `serial` | Unique, permanent identity (4 to 64 characters of `A-Z a-z 0-9 _ -`) | Printed / in firmware; in the backend registry |
| `claim_code` | Proves that whoever binds the monitor has it in hand (4 to 128 printable ASCII characters; at least 80 random bits recommended) | In firmware, readable over Bluetooth **only in pairing mode**; the registry stores its SHA-256 |
| Upload key | Authenticates direct uploads (`X-Device-Key`); only for monitors with their own connection | In firmware, never exposed over Bluetooth; the registry stores its SHA-256 |

The claim code and the upload key must be different values: a previous owner knows the
claim code and must not be able to send readings as the device.

Binding (`POST /api/v1/devices {serial, claim_code}`):

1. The app scans, the user picks a monitor, the app reads `serial` and `claim_code`.
2. The server checks the registry and the code. An unknown serial and a wrong code get the
   same answer (`bind_proof_invalid`), so serial numbers cannot be probed.
3. A monitor belongs to one account at a time. To change owner it must be unbound first
   (`device_bound_elsewhere` otherwise).

Why not bind by Bluetooth name alone: the names seen in the prototype
(`plantemoji_3C2A`) carry 16 bits, so anyone could claim monitors still in the warehouse.

For testing, `POST /dev/v1/devices` on a developer build creates virtual monitors and
returns their serial, claim code and upload key.

## 6. What the server derives

| Shown in the app | Source |
|---|---|
| Battery | `device.battery_pct`, else the newest reading's `battery_pct` |
| Signal (strong / medium / weak) | `device.rssi_dbm`: −65 dBm and better is strong, −80 and better medium |
| Firmware version | `device.firmware_version` |
| Emoji status and gauge labels | Latest reading against the plant type's ranges (`GET /api/v1/species`) |
| Offline | No new reading for two hours |

## 7. Open points with hardware

1. **Does every unit ship with a unique serial and a secret readable only in pairing
   mode?** Without a per-unit secret, binding cannot be protected against squatting. The
   backend has a switch for that case (`DEVICE_BIND_PROOF=none`), refused in production.
2. **Does the monitor keep time and buffer timestamped samples, and how many?** This sets
   how much history survives a phone being away, and whether the 30-day limit matters.
3. **Is there any network path besides Bluetooth?** If yes, each unit also needs an upload
   key, and the direct path is ready for it.
