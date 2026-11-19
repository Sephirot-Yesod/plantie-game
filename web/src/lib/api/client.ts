// The API client: openapi-fetch typed by the generated contract, on top of a fetch wrapper
// that does what the iOS app has to do on every call:
//
//   * send the access token, the in-app language and the installation id;
//   * when the access token is no longer accepted (401 token_expired, or 401 unauthorized
//     although a token was sent), refresh once and repeat the request;
//   * when the session is gone (session_revoked, refresh_token_invalid, or still
//     unauthorized after the refresh), forget it: the app is signed out.

import createClient from "openapi-fetch";

import { bumpData, clearSession, dataStore, prefsStore, sessionStore } from "../state";
import type { paths } from "./schema";
import type { ApiErrorBody, Tokens } from "./types";

export const API_BASE = "/api/v1";

// What every failed call throws. `code` is stable and is what the UI branches on;
// `detail` is already in the request's language and is what the UI shows.
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly detail: string;
  readonly params: Record<string, unknown>;
  readonly requestId: string;

  constructor(status: number, body: Partial<ApiErrorBody> | undefined) {
    const detail = body?.detail || `HTTP ${status}`;
    super(detail);
    this.name = "ApiError";
    this.status = status;
    this.code = body?.code || "unknown_error";
    this.detail = detail;
    this.params = (body?.params as Record<string, unknown> | undefined) ?? {};
    this.requestId = body?.request_id ?? "";
  }
}

// The message to show for anything a call can throw.
export function errorText(err: unknown): string {
  if (err instanceof ApiError) return err.detail;
  if (err instanceof Error) return err.message;
  return String(err);
}

export function errorCode(err: unknown): string {
  return err instanceof ApiError ? err.code : "";
}

// Free text for the API (names, the sign-in address): one line without control characters
// and without surrounding space. The contract refuses line breaks and tabs there (422
// invalid_request), and a paste into a text field can carry them.
export function singleLine(text: string): string {
  return text.replace(/[\u0000-\u001F\u007F]+/g, " ").trim();
}

function decorate(headers: Headers): void {
  const session = sessionStore.get();
  const prefs = prefsStore.get();
  // A monitor uploading with its own key (X-Device-Key) has no user token.
  if (session && !headers.has("X-Device-Key")) headers.set("Authorization", `Bearer ${session.accessToken}`);
  // The app's own language, not the browser's: the server prefers this header over the
  // language stored in the account, so a language switch applies to the very next call.
  headers.set("Accept-Language", prefs.lang);
  if (prefs.installationId) headers.set("X-Installation-Id", prefs.installationId);
}

async function codeOf(response: Response): Promise<string> {
  try {
    const body = (await response.clone().json()) as Partial<ApiErrorBody>;
    return typeof body.code === "string" ? body.code : "";
  } catch {
    return "";
  }
}

// Single-flight: when several requests find the access token expired at the same moment
// (the home screen fires a few in parallel), only one refresh call is made and the others
// wait for it. Refresh tokens rotate, so parallel refreshes would otherwise race each
// other. (The server tolerates such a race for 60 seconds, but a client should not rely
// on that.)
let refreshing: Promise<boolean> | null = null;

function refreshOnce(): Promise<boolean> {
  refreshing ??= doRefresh().finally(() => {
    refreshing = null;
  });
  return refreshing;
}

async function doRefresh(): Promise<boolean> {
  const before = sessionStore.get();
  if (!before) return false;
  const headers = new Headers({ "Content-Type": "application/json" });
  decorate(headers);
  const response = await fetch(`${API_BASE}/auth/refresh`, {
    method: "POST",
    headers,
    body: JSON.stringify({ refresh_token: before.refreshToken }),
  });
  if (response.ok) {
    const tokens = (await response.json()) as Tokens;
    // Always store the new refresh token: the old one stops working.
    sessionStore.set((s) =>
      s && s.userId === before.userId ? { ...s, accessToken: tokens.access_token, refreshToken: tokens.refresh_token } : s,
    );
    return true;
  }
  if (response.status === 401) clearSession(); // session_revoked or refresh_token_invalid
  return false;
}

// 401 codes that mean "this access token is not accepted" (as opposed to a wrong device
// key or a wrong sign-in code). `unauthorized` is what the server answers to a token it
// cannot read at all, for example one signed before the server's key changed.
const TOKEN_REJECTED = new Set(["token_expired", "unauthorized"]);

// Only 401 and 403 carry codes this wrapper acts on.
async function authCodeOf(response: Response): Promise<string> {
  return response.status === 401 || response.status === 403 ? codeOf(response) : "";
}

export async function authFetch(request: Request): Promise<Response> {
  const retry = request.clone(); // a request body can be sent only once
  decorate(request.headers);
  // The token this request carries; none when signed out or on the device-key path.
  let token = request.headers.get("Authorization")?.replace(/^Bearer /, "");

  let response = await fetch(request);
  let code = await authCodeOf(response);
  let retried = false;

  if (response.status === 401 && token && TOKEN_REJECTED.has(code)) {
    // Another request may have refreshed already while this one was in flight.
    const refreshed = sessionStore.get()?.accessToken !== token || (await refreshOnce().catch(() => false));
    const session = sessionStore.get();
    if (refreshed && session) {
      decorate(retry.headers);
      token = session.accessToken;
      response = await fetch(retry);
      code = await authCodeOf(response);
      retried = true;
    }
  }
  // The session is over when the server says so, or when it refuses even the token it has
  // just issued. (A refused refresh has already cleared the session in doRefresh.)
  const ended = code === "session_revoked" || code === "refresh_token_invalid" || (code === "unauthorized" && retried);
  if (response.status === 401 && token && ended && sessionStore.get()?.accessToken === token) {
    clearSession();
  }
  if (response.status === 403 && code === "account_pending_deletion" && dataStore.get().me?.user.status !== "pending_deletion") {
    bumpData(); // the phone reloads /me and switches to the "deletion pending" screen
  }
  return response;
}

export const api = createClient<paths>({ baseUrl: API_BASE, fetch: authFetch });

interface FetchResult<T> {
  data?: T;
  error?: unknown;
  response: Response;
}

// Turns openapi-fetch's { data, error } into "return the data or throw an ApiError".
export async function unwrap<T>(call: Promise<FetchResult<T>>): Promise<T> {
  const { data, error, response } = await call;
  if (!response.ok) throw new ApiError(response.status, (error ?? undefined) as Partial<ApiErrorBody> | undefined);
  return data as T;
}

// For the few calls that are not JSON-in/JSON-out (avatar upload, device-key ingest with a
// custom header). Goes through the same fetch wrapper.
export async function rawCall<T>(method: string, path: string, init: { body?: BodyInit; headers?: Record<string, string> } = {}): Promise<T> {
  const response = await authFetch(new Request(API_BASE + path, { method, body: init.body, headers: init.headers }));
  if (response.status === 204) return undefined as T;
  let body: unknown;
  try {
    body = await response.json();
  } catch {
    body = undefined;
  }
  if (!response.ok) throw new ApiError(response.status, body as Partial<ApiErrorBody> | undefined);
  return body as T;
}
