// The Device Lab's virtual monitors. A virtual device is a row in the server's device
// registry (created through the developer tools) plus, here in the browser, the values its
// "sensors" currently show. Readings always travel through the real ingest endpoints:
//
//   app path     POST /devices/{id}/readings           (the phone uploads for the device)
//   device path  POST /ingest/devices/{serial}/readings (the device uploads with its key)

import { api, rawCall, unwrap } from "./api/client";
import { dev, noteServerTime, serverNow, serverNowEstimate, type DevDeviceCreated, type DevDeviceRow } from "./api/dev";
import type { ReadingInput, ReadingsUploadResult } from "./api/types";
import { bumpData } from "./state";
import { createStore, loadStored, saveStored } from "./store";

export type UploadPath = "app" | "device";

export interface LabValues {
  temperature_c: number;
  humidity_pct: number;
  soil_moisture_pct: number;
  battery_pct: number;
  rssi_dbm: number;
}

export interface LabDevice {
  id: string;
  serial: string;
  ble_name: string;
  model: string;
  // The two secrets a real monitor would hold: the claim code proves possession when
  // binding, the ingest key signs direct uploads.
  claim_code: string;
  ingest_key: string;
  values: LabValues;
  // The reporting interval the device currently uses. It follows what the server asks
  // for in `desired.report_interval_min` after each upload.
  intervalMin: number;
  path: UploadPath;
  streamEverySec: number;
  streaming: boolean;
  last?: { at: string; ok: boolean; text: string };
}

export interface LabState {
  devices: LabDevice[];
  // From GET /dev/v1/devices: which serials are bound, and to whom.
  remote: Record<string, { bound: boolean; bound_to?: string }>;
  busy: Record<string, string>; // serial -> what it is doing ("backfill 3/9")
}

export const labStore = createStore<LabState>({ devices: [], remote: {}, busy: {} });

export const PRESETS: { id: string; label: string; values: Partial<LabValues> }[] = [
  { id: "healthy", label: "Healthy", values: { temperature_c: 23, humidity_pct: 55, soil_moisture_pct: 45 } },
  { id: "dry_soil", label: "Dry soil", values: { temperature_c: 23, humidity_pct: 50, soil_moisture_pct: 10 } },
  { id: "overwatered", label: "Overwatered", values: { temperature_c: 22, humidity_pct: 65, soil_moisture_pct: 93 } },
  { id: "heat", label: "Heat", values: { temperature_c: 38, humidity_pct: 35, soil_moisture_pct: 40 } },
  { id: "cold", label: "Cold", values: { temperature_c: 12, humidity_pct: 50, soil_moisture_pct: 45 } },
  { id: "dry_air", label: "Dry air", values: { temperature_c: 23, humidity_pct: 14, soil_moisture_pct: 45 } },
];

const DEFAULT_VALUES: LabValues = { temperature_c: 23, humidity_pct: 55, soil_moisture_pct: 45, battery_pct: 86, rssi_dbm: -58 };

export const FIRMWARE_VERSION = "2.1.4";

// ---- persistence ------------------------------------------------------------------------

let hydrated = false;

export function hydrateLab(): void {
  if (hydrated) return;
  hydrated = true;
  const devices = loadStored<LabDevice[]>("lab.devices", []).map((d) => ({ ...d, streaming: false, last: undefined }));
  labStore.set((s) => ({ ...s, devices }));
  labStore.subscribe(() => saveStored("lab.devices", labStore.get().devices));
}

export function patchDevice(serial: string, patch: Partial<LabDevice> | ((d: LabDevice) => Partial<LabDevice>)): void {
  labStore.set((s) => ({
    ...s,
    devices: s.devices.map((d) => (d.serial === serial ? { ...d, ...(typeof patch === "function" ? patch(d) : patch) } : d)),
  }));
}

function setBusy(serial: string, text: string | null): void {
  labStore.set((s) => {
    const busy = { ...s.busy };
    if (text === null) delete busy[serial];
    else busy[serial] = text;
    return { ...s, busy };
  });
}

export function findDevice(serial: string): LabDevice | undefined {
  return labStore.get().devices.find((d) => d.serial === serial);
}

// ---- registry ---------------------------------------------------------------------------

export async function createVirtualDevices(count: number): Promise<void> {
  const created = await dev<{ items: DevDeviceCreated[] }>("POST", "/devices", { count });
  labStore.set((s) => ({
    ...s,
    devices: [
      ...s.devices,
      ...created.items.map<LabDevice>((d) => ({
        ...d,
        values: { ...DEFAULT_VALUES },
        intervalMin: 10,
        path: "app",
        streamEverySec: 5,
        streaming: false,
      })),
    ],
  }));
  await syncRemote();
}

export function forgetDevice(serial: string): void {
  labStore.set((s) => ({ ...s, devices: s.devices.filter((d) => d.serial !== serial) }));
}

// Asks the server which registry devices are bound. Failing is fine (older server build).
export async function syncRemote(): Promise<void> {
  try {
    const list = await dev<{ items: DevDeviceRow[] }>("GET", "/devices");
    const remote: LabState["remote"] = {};
    for (const row of list.items) remote[row.serial] = { bound: row.bound, bound_to: row.bound_to };
    labStore.set((s) => ({ ...s, remote }));
  } catch {
    // keep what we had
  }
}

// ---- readings -----------------------------------------------------------------------------

// The same thresholds the server uses for a bound device's `signal` (doc/PROTOCOL.device.md),
// so the scan list and the Lab agree with what the device screen shows after binding.
export function signalLevel(rssi: number): "strong" | "medium" | "weak" {
  if (rssi >= -65) return "strong";
  if (rssi >= -80) return "medium";
  return "weak";
}

function reading(at: Date, v: Pick<LabValues, "temperature_c" | "humidity_pct" | "soil_moisture_pct" | "battery_pct">): ReadingInput {
  return {
    measured_at: new Date(Math.floor(at.getTime() / 1000) * 1000).toISOString().replace(".000Z", "Z"),
    temperature_c: round1(v.temperature_c),
    humidity_pct: round1(v.humidity_pct),
    soil_moisture_pct: round1(v.soil_moisture_pct),
    battery_pct: Math.round(v.battery_pct),
  };
}

function round1(n: number): number {
  return Math.round(n * 10) / 10;
}

export async function upload(device: LabDevice, readings: ReadingInput[], path: UploadPath): Promise<ReadingsUploadResult> {
  const body = {
    readings,
    device: {
      battery_pct: Math.round(device.values.battery_pct),
      rssi_dbm: Math.round(device.values.rssi_dbm),
      firmware_version: FIRMWARE_VERSION,
      report_interval_min: device.intervalMin,
    },
  };
  const result =
    path === "app"
      ? await unwrap(api.POST("/devices/{device_id}/readings", { params: { path: { device_id: device.id } }, body }))
      : await rawCall<ReadingsUploadResult>("POST", `/ingest/devices/${encodeURIComponent(device.serial)}/readings`, {
          body: JSON.stringify(body),
          headers: { "Content-Type": "application/json", "X-Device-Key": device.ingest_key },
        });
  noteServerTime(result.server_time);
  // A real device applies the interval the owner chose in the app; so does this one.
  if (result.desired.report_interval_min !== device.intervalMin) {
    patchDevice(device.serial, { intervalMin: result.desired.report_interval_min });
  }
  return result;
}

export function summarise(result: ReadingsUploadResult): string {
  const parts = [`accepted ${result.accepted}`];
  if (result.duplicates) parts.push(`duplicates ${result.duplicates}`);
  if (result.rejected.length) {
    const reasons: Record<string, number> = {};
    for (const r of result.rejected) reasons[r.reason] = (reasons[r.reason] ?? 0) + 1;
    parts.push("rejected " + Object.entries(reasons).map(([reason, n]) => `${n}× ${reason}`).join(", "));
  }
  parts.push(`desired interval ${result.desired.report_interval_min} min`);
  return parts.join(" · ");
}

// Records the outcome shown under a device. The time next to it is the server's, like the
// phone's status bar: once the clock was moved, the browser's own time matches nothing else.
export function note(serial: string, ok: boolean, text: string): void {
  patchDevice(serial, { last: { at: (serverNowEstimate() ?? new Date()).toLocaleTimeString(), ok, text } });
}

// Sends one reading with the device's current values, stamped with the server's time.
export async function sendNow(serial: string, pathOverride?: UploadPath): Promise<ReadingsUploadResult> {
  const device = findDevice(serial);
  if (!device) throw new Error(`Device ${serial} is not in the Device Lab of this browser.`);
  try {
    const now = await serverNow();
    const result = await upload(device, [reading(now, device.values)], pathOverride ?? device.path);
    note(serial, true, summarise(result));
    bumpData();
    return result;
  } catch (err) {
    note(serial, false, err instanceof Error ? err.message : String(err));
    throw err;
  }
}

// ---- synthetic history ------------------------------------------------------------------

// A small deterministic random generator, so the same device draws the same curve.
function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function hash(text: string): number {
  let h = 2166136261;
  for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 16777619);
  return h >>> 0;
}

// Builds a plausible past for a plant that ends at the device's current values:
//   - temperature: the current value plus a daily sine (coolest before dawn, warmest mid-afternoon);
//   - air humidity: mirrors the temperature (warm air reads drier);
//   - soil moisture: a sawtooth: it dries a little every hour and jumps up when "watered".
// The series is built backwards from `end`, so the last point is exactly what the sliders show.
export function synthesise(device: LabDevice, end: Date, days: number, stepMin: number): ReadingInput[] {
  const stepMs = stepMin * 60_000;
  const count = Math.floor((days * 86_400_000) / stepMs);
  const random = mulberry32(hash(device.serial));
  const v = device.values;

  const dayPhase = (ms: number) => {
    const d = new Date(ms);
    const hours = d.getHours() + d.getMinutes() / 60; // browser-local time of day
    return Math.sin(((hours - 9) / 24) * 2 * Math.PI); // +1 at 15:00, -1 at 03:00
  };
  const phaseNow = dayPhase(end.getTime());

  const wet = Math.min(95, v.soil_moisture_pct + 22);
  const dry = Math.max(3, v.soil_moisture_pct - 14);
  const dryPerHour = (wet - dry) / (4 * 24); // one watering cycle lasts about four days
  let soil = v.soil_moisture_pct;

  const out: ReadingInput[] = [];
  for (let i = 0; i < count; i++) {
    const ms = end.getTime() - i * stepMs;
    const phase = dayPhase(ms);
    const jitter = () => (random() - 0.5) * 0.6;
    out.push(
      reading(new Date(ms), {
        temperature_c: i === 0 ? v.temperature_c : clamp(v.temperature_c + 3 * (phase - phaseNow) + jitter(), -40, 85),
        humidity_pct: i === 0 ? v.humidity_pct : clamp(v.humidity_pct - 6 * (phase - phaseNow) + jitter() * 2, 0, 100),
        soil_moisture_pct: i === 0 ? v.soil_moisture_pct : clamp(soil + jitter() * 0.5, 0, 100),
        battery_pct: clamp(v.battery_pct + (i * stepMin) / (60 * 24 * 6), 0, 100), // ~1 % per six days
      }),
    );
    // Going back in time the soil gets wetter until the last watering, before which it was dry.
    soil += dryPerHour * (stepMin / 60);
    if (soil >= wet) soil = dry;
  }
  return out.reverse(); // oldest first
}

function clamp(n: number, lo: number, hi: number): number {
  return Math.min(hi, Math.max(lo, n));
}

export interface BackfillTotals {
  sent: number;
  accepted: number;
  duplicates: number;
  rejected: Record<string, number>;
}

// Fills the last `days` days with readings at the device's interval.
//
// The server refuses readings older than the moment the device was bound (they would
// belong to a previous owner). A freshly bound virtual device therefore first has its
// binding start moved back through the developer tools; the readings themselves then go
// through the real ingest endpoint, 500 at a time, exactly as an app that found a full
// buffer on the device would send them.
export async function backfill(serial: string, days: number): Promise<BackfillTotals> {
  const device = findDevice(serial);
  if (!device) throw new Error(`Device ${serial} is not in the Device Lab of this browser.`);
  const totals: BackfillTotals = { sent: 0, accepted: 0, duplicates: 0, rejected: {} };
  try {
    setBusy(serial, "moving the binding start back");
    await dev("POST", `/devices/${encodeURIComponent(serial)}/backdate-binding`, { days });
    const end = await serverNow();
    const series = synthesise(device, end, days, device.intervalMin);
    const batches = Math.ceil(series.length / 500);
    for (let i = 0; i < batches; i++) {
      setBusy(serial, `uploading batch ${i + 1} of ${batches}`);
      const fresh = findDevice(serial) ?? device;
      const result = await upload(fresh, series.slice(i * 500, (i + 1) * 500), fresh.path);
      totals.sent += Math.min(500, series.length - i * 500);
      totals.accepted += result.accepted;
      totals.duplicates += result.duplicates;
      for (const r of result.rejected) totals.rejected[r.reason] = (totals.rejected[r.reason] ?? 0) + 1;
    }
    const rejected = Object.entries(totals.rejected).map(([reason, n]) => `${n}× ${reason}`).join(", ");
    note(serial, true, `backfill ${days} d: sent ${totals.sent}, accepted ${totals.accepted}, duplicates ${totals.duplicates}${rejected ? `, rejected ${rejected}` : ""}`);
    bumpData();
    return totals;
  } catch (err) {
    note(serial, false, err instanceof Error ? err.message : String(err));
    throw err;
  } finally {
    setBusy(serial, null);
  }
}
