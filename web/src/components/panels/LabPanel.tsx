"use client";

// Device Lab: stands in for the hardware. Virtual monitors are created in the server's
// device registry; their "sensor values" are the sliders below; what they send goes
// through the same two endpoints a real monitor (or the app on its behalf) would use.

import { useEffect, useState } from "react";

import { errorText } from "@/lib/api/client";
import { dev, loadDevState } from "@/lib/api/dev";
import {
  backfill,
  createVirtualDevices,
  forgetDevice,
  type LabDevice,
  labStore,
  type LabValues,
  note,
  patchDevice,
  powerOn,
  PRESETS,
  sendNow,
  signalLevel,
  syncRemote,
  type UploadPath,
} from "@/lib/lab";
import { bumpData, dataStore, sessionStore } from "@/lib/state";
import { useStore } from "@/lib/store";

import { Button, Card, Chip, ConfirmButton, Mono, Outcome, Panel, TextInput } from "./kit";

const SLIDERS: { key: keyof LabValues; label: string; min: number; max: number; step: number; unit: string }[] = [
  { key: "temperature_c", label: "Temperature", min: -10, max: 50, step: 0.5, unit: "°C" },
  { key: "humidity_pct", label: "Air humidity", min: 0, max: 100, step: 1, unit: "%" },
  { key: "soil_moisture_pct", label: "Soil moisture", min: 0, max: 100, step: 1, unit: "%" },
  { key: "battery_pct", label: "Battery", min: 0, max: 100, step: 1, unit: "%" },
  { key: "rssi_dbm", label: "Signal (RSSI)", min: -100, max: -30, step: 1, unit: "dBm" },
];

const OFFLINE_ADVANCE_SECONDS = 2 * 3600 + 5 * 60; // the server calls a device offline after two hours without data

function DeviceCard({ device }: { device: LabDevice }) {
  const lab = useStore(labStore);
  const session = useStore(sessionStore);
  const data = useStore(dataStore);
  const [days, setDays] = useState(7);
  const [showSecrets, setShowSecrets] = useState(false);
  const [working, setWorking] = useState(false);

  const remote = lab.remote[device.serial];
  const mine = data.home?.device?.serial === device.serial;
  const busy = lab.busy[device.serial];

  async function run(action: () => Promise<unknown>) {
    setWorking(true);
    try {
      await action();
    } catch {
      // the device card shows the failure (lab.ts records it as the last result)
    } finally {
      setWorking(false);
    }
  }

  async function goOffline() {
    patchDevice(device.serial, { streaming: false });
    try {
      await dev("POST", "/clock/advance", { seconds: OFFLINE_ADVANCE_SECONDS });
      await loadDevState();
      note(device.serial, true, "streaming stopped; server clock moved 2 h 5 min ahead");
      bumpData();
    } catch (err) {
      note(device.serial, false, errorText(err));
    }
  }

  const appPathBlocked = device.path === "app" && !mine;

  return (
    <Card
      title={
        <span className="flex flex-wrap items-center gap-2">
          <span>📟 {device.ble_name}</span>
          {mine ? <Chip tone="green">bound to the signed-in account</Chip> : remote?.bound ? <Chip tone="amber">bound{remote.bound_to ? ` to ${remote.bound_to}` : ""}</Chip> : <Chip>not bound</Chip>}
          {device.streaming ? <Chip tone="violet">streaming every {device.streamEverySec} s</Chip> : null}
          <Chip>{signalLevel(device.values.rssi_dbm)} signal</Chip>
        </span>
      }
      aside={
        <span title="Removes it from this browser's Lab only; the registry row on the server stays.">
          <ConfirmButton onConfirm={() => forgetDevice(device.serial)}>Remove</ConfirmButton>
        </span>
      }
    >
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm text-stone-600">
        <span>
          Serial <Mono>{device.serial}</Mono>
        </span>
        <span>Model {device.model}</span>
        <span>Reports every {device.intervalMin} min</span>
        <button className="text-lime-700 underline" onClick={() => setShowSecrets((s) => !s)}>
          {showSecrets ? "hide secrets" : "show secrets"}
        </button>
      </div>
      {showSecrets ? (
        <div className="mt-2 space-y-1 text-sm text-stone-600">
          <div>
            Claim code (only when the server runs with DEVICE_BIND_PROOF=claim_code; plantie's hardware has none): <Mono wrap>{device.claim_code}</Mono>
          </div>
          <div>
            Ingest key (signs uploads on the HTTP device path): <Mono wrap>{device.ingest_key}</Mono>
          </div>
        </div>
      ) : null}

      <div className="mt-4 grid gap-x-6 gap-y-3 md:grid-cols-2">
        {SLIDERS.map((s) => (
          <label key={s.key} className="block text-sm">
            <span className="flex justify-between text-stone-600">
              <span>{s.label}</span>
              <span className="font-semibold text-stone-800 tabular-nums">
                {device.values[s.key]} {s.unit}
              </span>
            </span>
            <input
              type="range"
              className="mt-1 w-full accent-lime-600"
              min={s.min}
              max={s.max}
              step={s.step}
              value={device.values[s.key]}
              onChange={(e) => patchDevice(device.serial, (d) => ({ values: { ...d.values, [s.key]: Number(e.target.value) } }))}
            />
          </label>
        ))}
        <div className="text-sm">
          <div className="text-stone-600">Presets</div>
          <div className="mt-1 flex flex-wrap gap-1.5">
            {PRESETS.map((p) => (
              <Button key={p.id} onClick={() => patchDevice(device.serial, (d) => ({ values: { ...d.values, ...p.values } }))}>
                {p.label}
              </Button>
            ))}
          </div>
        </div>
      </div>

      <div className="mt-4 flex flex-wrap items-center gap-x-5 gap-y-2 border-t border-stone-100 pt-3 text-sm">
        <span className="text-stone-600">Upload as</span>
        {(
          [
            ["iot", "the monitor, through AWS IoT (what the hardware does)"],
            ["app", "an app over HTTP (bearer token)"],
            ["device", "a device over HTTP (X-Device-Key)"],
          ] as [UploadPath, string][]
        ).map(([value, label]) => (
          <label key={value} className="flex items-center gap-1.5">
            <input type="radio" className="accent-lime-600" checked={device.path === value} onChange={() => patchDevice(device.serial, { path: value })} />
            {label}
          </label>
        ))}
      </div>
      {appPathBlocked ? (
        <p className="mt-1 text-xs text-amber-700">
          The app path needs the owner: {session ? "bind this device on the phone first" : "sign in on the phone and bind this device"}, or switch to another path.
        </p>
      ) : null}

      <div className="mt-3 flex flex-wrap items-center gap-2">
        <Button tone="primary" disabled={working || !!busy} onClick={() => void run(() => sendNow(device.serial))}>
          Send now
        </Button>
        {device.streaming ? (
          <Button onClick={() => patchDevice(device.serial, { streaming: false })}>Stop streaming</Button>
        ) : (
          <Button disabled={!!busy} onClick={() => patchDevice(device.serial, { streaming: true })}>
            Auto-stream
          </Button>
        )}
        <span className="flex items-center gap-1 text-sm text-stone-600">
          every
          <TextInput
            type="number"
            min={1}
            max={600}
            className="w-16"
            value={device.streamEverySec}
            onChange={(e) => patchDevice(device.serial, { streamEverySec: Math.max(1, Math.min(600, Number(e.target.value) || 1)) })}
          />
          s
        </span>
        <span className="mx-1 h-5 w-px bg-stone-200" />
        <Button disabled={working || !!busy} onClick={() => void run(() => backfill(device.serial, days))}>
          Backfill
        </Button>
        <select className="rounded-lg border border-stone-300 bg-white px-2 py-1.5 text-sm" value={days} onChange={(e) => setDays(Number(e.target.value))}>
          {[1, 3, 7, 14, 30].map((d) => (
            <option key={d} value={d}>
              last {d} day{d === 1 ? "" : "s"}
            </option>
          ))}
        </select>
        <span className="mx-1 h-5 w-px bg-stone-200" />
        <Button disabled={working || !!busy} onClick={() => void goOffline()} title="Stops streaming and moves the server clock 2 h 5 min ahead">
          Go offline
        </Button>
        <Button
          disabled={working || !!busy}
          title="Sends the start-up message a monitor sends when it has joined Wi-Fi"
          onClick={() =>
            void run(async () => {
              try {
                await powerOn(device.serial);
                note(device.serial, true, "reported in (start-up message)");
              } catch (err) {
                note(device.serial, false, errorText(err));
              }
            })
          }
        >
          Report in
        </Button>
      </div>

      {busy ? <div className="mt-2 text-sm text-violet-700">⏳ {busy}</div> : null}
      <Outcome value={device.last ? { ok: device.last.ok, text: `${device.last.at} (server time) · ${device.last.text}` } : null} />
    </Card>
  );
}

export function LabPanel() {
  const lab = useStore(labStore);
  const [count, setCount] = useState(1);
  const [outcome, setOutcome] = useState<{ ok: boolean; text: string } | null>(null);
  const [creating, setCreating] = useState(false);

  useEffect(() => {
    void syncRemote();
  }, []);

  async function create() {
    setCreating(true);
    setOutcome(null);
    try {
      await createVirtualDevices(count);
      setOutcome({ ok: true, text: `Created ${count} virtual device${count === 1 ? "" : "s"}. On the phone: Monitor → Bind Device Now.` });
    } catch (err) {
      setOutcome({ ok: false, text: errorText(err) });
    } finally {
      setCreating(false);
    }
  }

  return (
    <Panel
      title="Device Lab"
      intro={
        <>
          Virtual plantemoji monitors. Create one, bind it on the phone, then drive its sensors from here. Readings are stamped with the{" "}
          <b>server&apos;s</b> time (see Dev Tools: the clock can be moved). By default a monitor reports the way the hardware does: it publishes
          messages of the plantie device protocol, and a developer endpoint stands in for AWS IoT and its queue. Backfill fills the past (over HTTP)
          with a daily temperature curve and a watering sawtooth that end at the values the sliders show. <b>Go offline</b> stops streaming and moves
          the server clock 2 h 5 min ahead, because &quot;offline&quot; means no data for more than two hours; a monitor that has been silent that
          long must <b>report in</b> before it can be bound.
        </>
      }
    >
      <Card title="Create">
        <div className="flex flex-wrap items-center gap-2">
          <TextInput type="number" min={1} max={10} className="w-16" value={count} onChange={(e) => setCount(Math.max(1, Math.min(10, Number(e.target.value) || 1)))} />
          <Button tone="primary" disabled={creating} onClick={() => void create()}>
            Create virtual device{count === 1 ? "" : "s"}
          </Button>
          <Button onClick={() => void syncRemote()}>Refresh bound state</Button>
          <span className="text-sm text-stone-500">
            {lab.devices.length} in this browser. The secrets are shown once by the server and kept in this browser&apos;s storage.
          </span>
        </div>
        <Outcome value={outcome} />
      </Card>

      {lab.devices.length === 0 ? (
        <p className="text-sm text-stone-500">No virtual devices yet.</p>
      ) : (
        lab.devices.map((device) => <DeviceCard key={device.serial} device={device} />)
      )}
    </Panel>
  );
}
