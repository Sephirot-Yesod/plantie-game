// The server's developer endpoints (/dev/v1). They exist only in a server built with
// `-tags devtools`, need DEV_TOOLS_ENABLED and this token, and are not part of the OpenAPI
// contract: the iOS app never calls them. They are what lets the simulator stand in for
// hardware, e-mail and the passing of time.

import { createStore } from "../store";
import { ApiError } from "./client";
import type { ApiErrorBody } from "./types";

const TOKEN = process.env.NEXT_PUBLIC_DEV_TOOLS_TOKEN || "local-dev-token";

export interface DevState {
  server_time: string;
  real_time: string;
  clock_offset_seconds: number;
  environment: string;
  scheduler_enabled: boolean;
  sweeps: string[];
  free_diagnoses: number;
  offline_after_s: number;
  unbind_retention_days: number;
  deletion_grace_days: number;
}

export interface OutboxItem {
  channel: string;
  to: string;
  subject: string;
  body: string;
  code: string;
  sent_at: string;
}

// A virtual device as created by POST /dev/v1/devices. The two secrets are shown only
// there, exactly as a real monitor would hand them over via Bluetooth (claim code) or keep
// them in its firmware (ingest key).
export interface DevDeviceCreated {
  id: string;
  serial: string;
  ble_name: string;
  model: string;
  claim_code: string;
  ingest_key: string;
}

export interface DevDeviceRow {
  id: string;
  serial: string;
  ble_name?: string;
  model: string;
  bound: boolean;
  bound_to?: string;
}

export async function dev<T>(method: string, path: string, body?: unknown): Promise<T> {
  const response = await fetch(`/dev/v1${path}`, {
    method,
    headers: { "X-Dev-Token": TOKEN, ...(body === undefined ? {} : { "Content-Type": "application/json" }) },
    body: body === undefined ? undefined : JSON.stringify(body),
    cache: "no-store",
  });
  let parsed: unknown;
  try {
    parsed = await response.json();
  } catch {
    parsed = undefined;
  }
  if (!response.ok) {
    const envelope = parsed as Partial<ApiErrorBody> | undefined;
    if (response.status === 404 && envelope?.code === "not_found") {
      throw new ApiError(404, { ...envelope, detail: `The server has no ${method} /dev/v1${path} (yet), or nothing matched.` });
    }
    throw new ApiError(response.status, envelope);
  }
  return parsed as T;
}

// ---- the server's clock ---------------------------------------------------------------
//
// The server's business clock can be moved forward with the developer tools, so the
// browser's clock is useless for stamping readings: a reading "from the browser's now"
// would look hours or weeks old to a server whose clock was advanced. Everything the Lab
// sends is stamped with server time instead.

export const devStateStore = createStore<DevState | null>(null);

let offsetMs: number | null = null;
let syncedAt = 0;

// Records the server's time from any response that carries it. The server reports whole
// seconds (truncated), so the true time is up to one second later; we take that upper
// bound. A reading stamped slightly ahead is fine (the server tolerates five minutes),
// one stamped before the moment its device was bound would be rejected.
export function noteServerTime(iso: string): void {
  const parsed = Date.parse(iso);
  if (Number.isNaN(parsed)) return;
  offsetMs = parsed + 1000 - Date.now();
  syncedAt = Date.now();
}

export async function loadDevState(): Promise<DevState> {
  const state = await dev<DevState>("GET", "/state");
  noteServerTime(state.server_time);
  devStateStore.set(state);
  return state;
}

// The server's current time, re-synchronised when the last look is older than 15 seconds.
export async function serverNow(): Promise<Date> {
  if (offsetMs === null || Date.now() - syncedAt > 15_000) {
    await loadDevState();
  }
  return new Date(Date.now() + (offsetMs ?? 0));
}

// The last known estimate without a network call (for display); null before the first sync.
export function serverNowEstimate(): Date | null {
  return offsetMs === null ? null : new Date(Date.now() + offsetMs);
}

export function forgetServerClock(): void {
  offsetMs = null;
}
