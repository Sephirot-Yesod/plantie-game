// Application state of the simulator: who is signed in, the app preferences, and the
// phone's navigation. Everything lives in module-level stores (see ./store) so that it
// survives route changes between the Guide, Device Lab and Dev Tools panels.

import type { AppConfig, Home, Me, TemperatureUnit } from "./api/types";
import { createStore, loadStored, saveStored } from "./store";

// ---- session ------------------------------------------------------------------------

export interface SessionState {
  accessToken: string;
  refreshToken: string;
  userId: string;
  email?: string;
}

export const sessionStore = createStore<SessionState | null>(null);

// ---- preferences that exist before sign-in ------------------------------------------

export interface Prefs {
  lang: string;
  unit: TemperatureUnit;
  // Generated once per browser profile; the stand-in for the app's Keychain value.
  installationId: string;
}

export const prefsStore = createStore<Prefs>({ lang: "en", unit: "celsius", installationId: "" });

// ---- GET /app/config ------------------------------------------------------------------

// What the app reads first on every launch: sign-in methods and the limits it shows or
// enforces. Null until the answer is there; screens fall back to the documented defaults.
export const configStore = createStore<AppConfig | null>(null);

// ---- data shared between the phone and the side panels ------------------------------

export interface DataState {
  me: Me | null;
  home: Home | null;
  // False until the first answer (or failure) of /me and /home after sign-in, so the
  // Monitor tab can show a skeleton instead of flashing the onboarding screen.
  loaded: boolean;
  error: string | null;
  // Bumped whenever something changed on the server that visible screens should pick up
  // (the Lab sent readings, Dev Tools moved the clock or granted VIP, ...).
  tick: number;
}

export const dataStore = createStore<DataState>({ me: null, home: null, loaded: false, error: null, tick: 0 });

export function bumpData(): void {
  dataStore.set((d) => ({ ...d, tick: d.tick + 1 }));
}

// ---- phone navigation ---------------------------------------------------------------

export type Tab = "monitor" | "shop" | "me";

export type ScreenId =
  | "signin"
  | "scan"
  | "bind"
  | "bind_ok"
  | "device"
  | "history"
  | "diagnosis"
  | "diag_report"
  | "plant"
  | "edit_profile"
  | "points";

export interface Screen {
  id: ScreenId;
  params?: Record<string, unknown>;
}

export interface NavState {
  tab: Tab;
  // Screens pushed on top of the tab's root, innermost last (the prototype's navStack).
  stack: Screen[];
  drawer: boolean;
  langSheet: boolean;
  toast: { text: string; id: number } | null;
}

export const navStore = createStore<NavState>({ tab: "monitor", stack: [], drawer: false, langSheet: false, toast: null });

export const nav = {
  go(id: ScreenId, params?: Record<string, unknown>) {
    navStore.set((n) => ({ ...n, drawer: false, stack: [...n.stack, { id, params }] }));
  },
  replace(id: ScreenId, params?: Record<string, unknown>) {
    navStore.set((n) => ({ ...n, drawer: false, stack: [...n.stack.slice(0, -1), { id, params }] }));
  },
  back() {
    navStore.set((n) => ({ ...n, stack: n.stack.slice(0, -1) }));
  },
  tab(tab: Tab) {
    navStore.set((n) => ({ ...n, tab, stack: [], drawer: false }));
  },
  home() {
    navStore.set((n) => ({ ...n, tab: "monitor", stack: [], drawer: false }));
  },
  drawer(open: boolean) {
    navStore.set((n) => ({ ...n, drawer: open }));
  },
  langSheet(open: boolean) {
    navStore.set((n) => ({ ...n, langSheet: open }));
  },
};

// A yes/no question shown as a sheet inside the phone.
export interface ConfirmRequest {
  text: string;
  confirmLabel: string;
  cancelLabel: string;
  danger?: boolean;
  onConfirm: () => void | Promise<void>;
}

export const confirmStore = createStore<ConfirmRequest | null>(null);

let toastSeq = 0;

export function toast(text: string): void {
  const id = ++toastSeq;
  navStore.set((n) => ({ ...n, toast: { text, id } }));
  window.setTimeout(() => {
    navStore.set((n) => (n.toast?.id === id ? { ...n, toast: null } : n));
  }, 2600);
}

// ---- persistence ----------------------------------------------------------------------

let hydrated = false;

// Reads what an earlier visit stored. Runs once, in the browser, before the UI renders:
// the server-rendered shell is a placeholder, so there is no hydration mismatch.
export function hydrateState(): void {
  if (hydrated) return;
  hydrated = true;

  sessionStore.set(loadStored<SessionState | null>("session", null));
  const prefs = loadStored<Partial<Prefs>>("prefs", {});
  prefsStore.set({
    lang: prefs.lang ?? "en",
    unit: prefs.unit ?? "celsius",
    installationId: prefs.installationId || crypto.randomUUID(),
  });

  sessionStore.subscribe(() => saveStored("session", sessionStore.get()));
  prefsStore.subscribe(() => saveStored("prefs", prefsStore.get()));
  saveStored("prefs", prefsStore.get());
}

// Forgets the signed-in account on this "phone" (the server session is handled by the caller).
export function clearSession(): void {
  sessionStore.set(null);
  dataStore.set((d) => ({ me: null, home: null, loaded: false, error: null, tick: d.tick + 1 }));
  navStore.set((n) => ({ ...n, tab: "monitor", stack: [], drawer: false, langSheet: false }));
}
