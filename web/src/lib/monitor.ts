// The receiving end of a virtual monitor: what the firmware does with what the server
// sends (doc/PROTOCOL.device.md, section 7).
//
// With IOT_LINK=simulated the server talks to a stand-in for AWS IoT, and the developer
// endpoints under /dev/v1/iot let this code be the monitor behind it:
//
//   plugged in   the monitor is connected: it receives a display message, writes it to its
//                face over "Bluetooth" and acknowledges (gatt_written), or reports a failure
//   on battery   it sleeps: after each report it reads its display shadow, writes what the
//                document says and answers in the reported part of the shadow

import { dev, serverNowEstimate } from "./api/dev";
import { type AnswerMode, faceOf, findDevice, patchDevice, powerOf, sendNow, type UploadOutcome } from "./lab";
import { createStore } from "./store";

// The display message of the device protocol (t5.display.v1).
export interface DisplayCommand {
  schema_version: string;
  type: string;
  device_id: string;
  binding_epoch: string;
  revision: number;
  sub_device_id: string;
  emoji: string;
  ble_command: string;
  created_at: number;
}

// GET /dev/v1/iot/monitors/{serial}: what arrived for the monitor and where the server
// stands with reaching it.
export interface MonitorState {
  serial: string;
  link: string; // "simulated" locally
  topic: string;
  ack_topic: string;
  shadow_name: string;
  publisher: boolean; // display messages are switched on
  shadows: boolean; // the battery shadow is switched on for this monitor
  messages: { seq: number; topic: string; payload: DisplayCommand; at: string }[];
  shadow?: { version: number; desired?: { display?: Record<string, unknown> }; reported?: Record<string, unknown> };
  face?: { face_id: string | null; epoch: string; power_mode: string; reported_at: string };
  delivery?: {
    status: string; // pending | sending | waiting_ack | succeeded | failed
    attempts: number;
    revision: number | null;
    ack_status: string | null;
    last_error: string | null;
  };
  shadow_sync?: {
    status: string; // pending | cloud_saved | device_written | device_inactive | device_failed | unconfirmed
    revision: number;
    last_error: string | null;
  };
}

// serial -> what the last look found (not kept across reloads).
export const monitorStore = createStore<Record<string, MonitorState>>({});

// The same faces the server names in Mood.emoji. The real face has its own artwork
// (emoji-<code>.gif); this is what the Lab draws instead.
export const FACE_ART: Record<string, string> = {
  happy: "😊",
  thirsty: "🥺",
  drowned: "😵",
  hot: "🥵",
  cold: "😬",
  frozen: "🥶",
  dry: "😣",
  stuffy: "😮‍💨",
  doze_off: "😪",
  hibernation: "😴",
  peaceful: "😌",
};

// Every field of the shadow document (t5.display-shadow.v1). A shadow merges what is
// written into what is there, so the answer names each one, with null for those the
// document does not have: otherwise an emoji from an earlier answer would stay for ever.
const SHADOW_FIELDS = [
  "schema_version",
  "device_id",
  "binding_id",
  "binding_epoch",
  "sub_device_id",
  "status",
  "emoji",
  "ble_command",
  "source_ts",
  "evaluated_ts",
  "evaluation_id",
  "result_kind",
  "revision",
];
const SHADOW_IDENTITY = ["revision", "device_id", "binding_id", "binding_epoch", "sub_device_id", "evaluated_ts"];

function stamp(): string {
  return (serverNowEstimate() ?? new Date()).toLocaleTimeString();
}

function nowSeconds(): number {
  return Math.floor((serverNowEstimate() ?? new Date()).getTime() / 1000);
}

async function look(serial: string, after: number): Promise<MonitorState> {
  const state = await dev<MonitorState>("GET", `/iot/monitors/${encodeURIComponent(serial)}?after=${after}`);
  monitorStore.set((s) => ({ ...s, [serial]: state }));
  return state;
}

// Refreshes what the Lab shows about a monitor without acting on anything.
export async function refreshMonitor(serial: string): Promise<void> {
  const device = findDevice(serial);
  if (!device) return;
  try {
    await look(serial, device.inboxSeq ?? 0);
  } catch {
    // an older server build has no such endpoint; the card simply shows nothing
  }
}

// One turn of the firmware's loop. Returns whether there was anything to do.
export async function monitorTick(serial: string): Promise<boolean> {
  const device = findDevice(serial);
  if (!device) return false;
  const state = await look(serial, device.inboxSeq ?? 0);
  const face = faceOf(device);
  const power = powerOf(device);
  const mode: AnswerMode = device.answer ?? "ack";
  let handled = false;

  // Display messages reach a monitor only while it is plugged in and connected. The broker
  // keeps nothing for one that sleeps.
  for (const message of state.messages) {
    handled = true;
    patchDevice(serial, { inboxSeq: message.seq });
    if (power !== "active" || mode === "silent") continue;
    const cmd = message.payload;
    // The firmware writes only to the face the command names.
    const written = mode === "ack" && face.attached && face.id === cmd.sub_device_id;
    await dev("POST", "/iot/display-ack", {
      schema_version: "t5.display-ack.v1",
      type: "display_ack",
      id: serial,
      binding_epoch: cmd.binding_epoch,
      revision: cmd.revision,
      sub_device_id: cmd.sub_device_id,
      status: written ? "gatt_written" : "failed",
      ts: nowSeconds(),
      error_code: written ? null : mode === "fail" ? "BLE_TIMEOUT" : "FACE_NOT_FOUND",
    });
    if (written) {
      patchDevice(serial, { screen: { code: cmd.emoji, command: cmd.ble_command, revision: cmd.revision, via: "message", at: stamp() } });
    }
  }

  // A monitor on battery reads the shadow instead, once per revision of the document.
  const doc = state.shadow?.desired?.display;
  if (power === "battery" && doc && typeof doc.revision === "number" && doc.revision !== device.shadowRevision && mode !== "silent") {
    handled = true;
    const ready = doc.status === "ready";
    const status = !ready ? "inactive" : mode === "fail" ? "failed" : "written";
    const echo: Record<string, unknown> = {};
    for (const field of SHADOW_FIELDS) echo[field] = doc[field] ?? null;
    const result: Record<string, unknown> = { status, error_code: status === "failed" ? "ble_timeout" : "" };
    for (const field of SHADOW_IDENTITY) result[field] = doc[field] ?? null;
    await dev("POST", `/iot/monitors/${encodeURIComponent(serial)}/shadow`, { reported: { display: echo, apply_result: result } });
    patchDevice(serial, { shadowRevision: doc.revision });
    if (status === "written") {
      patchDevice(serial, {
        screen: { code: String(doc.emoji), command: String(doc.ble_command), revision: doc.revision, via: "shadow", at: stamp() },
      });
    }
  }
  if (handled) await refreshMonitor(serial);
  return handled;
}

// After a report the server needs a moment: its sender looks for work once a second, the
// shadow writer every two seconds, and it looks for the monitor's answer some seconds
// later. So the firmware loop runs a few times, then once more for the final state.
const watchers: Record<string, number> = {};
const LOOK_AFTER_MS = [500, 1300, 2600, 4500, 8000, 12000];

export function watchMonitor(serial: string): void {
  const run = (watchers[serial] = (watchers[serial] ?? 0) + 1);
  LOOK_AFTER_MS.forEach((delay) => {
    window.setTimeout(() => {
      if (watchers[serial] !== run) return; // a newer report took over
      void monitorTick(serial).catch(() => undefined);
    }, delay);
  });
}

// Sends a reading with the device's current values and then plays the receiving end.
export async function reportNow(serial: string): Promise<UploadOutcome> {
  const result = await sendNow(serial);
  if ((findDevice(serial)?.path ?? "iot") === "iot") watchMonitor(serial);
  return result;
}
