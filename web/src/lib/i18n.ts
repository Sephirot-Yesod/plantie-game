// Translations, the way the PRD asks the iOS app to handle them (FR-11): the language
// pack comes from the backend and can change without an app release; a copy of the
// English text is built in so the UI is never blank; a missing key falls back to English.
//
//   t(key) = text from the downloaded bundle
//          → else the built-in English baseline
//          → else ⟦key⟧, which is visible enough to be noticed
//
// The baseline is imported from the server's seed files (server/seed/i18n), not copied,
// so the simulator cannot drift from what the backend serves.

import appTable from "@seed/i18n/app.json";
import seedDe from "@seed/i18n/de.json";
import seedEn from "@seed/i18n/en.json";
import seedEs from "@seed/i18n/es.json";
import seedFr from "@seed/i18n/fr.json";
import seedZh from "@seed/i18n/zh.json";

import { API_BASE } from "./api/client";
import type { Bundle } from "./api/types";
import { prefsStore } from "./state";
import { createStore, loadStored, removeStoredWithPrefix, saveStored, useStore } from "./store";

export type Messages = Record<string, string>;
export type Params = Record<string, string | number>;

export const LANGUAGES: { code: string; name: string }[] = [
  { code: "en", name: "English" },
  { code: "de", name: "Deutsch" },
  { code: "fr", name: "Français" },
  { code: "es", name: "Español" },
  { code: "zh", name: "中文" },
];

const table = appTable as Record<string, Record<string, string>>;

function column(locale: string): Messages {
  const out: Messages = {};
  for (const [key, texts] of Object.entries(table)) {
    if (texts[locale] !== undefined) out[key] = texts[locale];
  }
  return out;
}

// What `server seed` loads, per language. Dev Tools uses it to restore a deleted key.
export const SEED: Record<string, Messages> = {
  en: { ...(seedEn as Messages), ...column("en") },
  de: { ...(seedDe as Messages), ...column("de") },
  fr: { ...(seedFr as Messages), ...column("fr") },
  es: { ...(seedEs as Messages), ...column("es") },
  zh: { ...(seedZh as Messages), ...column("zh") },
};

const BASELINE: Messages = SEED.en;

export interface BundleState {
  lang: string;
  messages: Messages;
  version: string | null;
  // Where the texts on screen come from right now.
  source: "baseline" | "cache" | "server";
  error?: string;
}

export const bundleStore = createStore<BundleState>({ lang: "en", messages: {}, version: null, source: "baseline" });

// Keys that could not be served properly, for the Dev Tools counter. Plain sets, not a
// store: t() runs during rendering and must not trigger updates.
export const missingKeys = new Set<string>(); // in neither the bundle nor the baseline
export const baselineKeys = new Set<string>(); // not in the bundle, served from the baseline

export function fill(text: string, params?: Params): string {
  if (!params) return text;
  return text.replace(/\{([a-z0-9_]+)\}/g, (whole, name: string) => (name in params ? String(params[name]) : whole));
}

export function t(key: string, params?: Params): string {
  const state = bundleStore.get();
  let text = state.messages[key];
  if (text === undefined) {
    text = BASELINE[key];
    if (text === undefined) {
      missingKeys.add(key);
      return `⟦${key}⟧`;
    }
    if (state.source === "server") baselineKeys.add(key);
  }
  return fill(text, params);
}

// Use inside components: re-renders them when the bundle or the language changes.
export function useT(): typeof t {
  useStore(bundleStore);
  return t;
}

interface CachedBundle {
  etag: string;
  version: string;
  messages: Messages;
}

// Loads the language pack for `lang`. The cached copy (if any) is shown at once; the
// server is then asked with If-None-Match and answers 304 when nothing changed.
export async function loadBundle(lang: string, options: { force?: boolean } = {}): Promise<void> {
  const cached = options.force ? null : loadStored<CachedBundle | null>(`i18n.${lang}`, null);
  bundleStore.set(
    cached
      ? { lang, messages: cached.messages, version: cached.version, source: "cache" }
      : { lang, messages: {}, version: null, source: "baseline" },
  );
  document.documentElement.lang = lang === "zh" ? "zh-CN" : lang;

  try {
    const response = await fetch(`${API_BASE}/i18n/bundles/${encodeURIComponent(lang)}`, {
      headers: cached ? { "If-None-Match": cached.etag } : {},
      cache: "no-store", // our own cache above is the one being demonstrated
    });
    if (prefsStore.get().lang !== lang) return; // the user switched again meanwhile
    if (response.status === 304 && cached) {
      bundleStore.set({ lang, messages: cached.messages, version: cached.version, source: "server" });
      return;
    }
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const bundle = (await response.json()) as Bundle;
    const messages = bundle.messages as Messages;
    saveStored(`i18n.${lang}`, { etag: response.headers.get("ETag") ?? `"${bundle.version}"`, version: bundle.version, messages } satisfies CachedBundle);
    missingKeys.clear();
    baselineKeys.clear();
    bundleStore.set({ lang, messages, version: bundle.version, source: "server" });
  } catch (err) {
    // Offline or server down: keep showing the cache or the baseline.
    if (prefsStore.get().lang === lang) {
      bundleStore.set((b) => ({ ...b, error: err instanceof Error ? err.message : String(err) }));
    }
  }
}

export function clearBundleCache(): void {
  removeStoredWithPrefix("i18n.");
}

// ---- formatting -------------------------------------------------------------------------

export function intlLocale(lang: string): string {
  return lang === "zh" ? "zh-CN" : lang;
}

export function formatDateTime(iso: string | undefined, lang: string, options?: Intl.DateTimeFormatOptions): string {
  if (!iso) return "–";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return new Intl.DateTimeFormat(intlLocale(lang), options ?? { dateStyle: "medium", timeStyle: "short" }).format(date);
}

export function formatDate(iso: string | undefined, lang: string): string {
  return formatDateTime(iso, lang, { dateStyle: "medium" });
}

// Temperatures travel in °C; the unit is a display preference (PRD FR-12).
export function formatTemperature(celsius: number | undefined, unit: string, digits = 1): string {
  if (celsius === undefined || celsius === null) return "–";
  const value = unit === "fahrenheit" ? (celsius * 9) / 5 + 32 : celsius;
  return `${value.toFixed(digits)}${unit === "fahrenheit" ? "°F" : "°C"}`;
}

export function formatPercent(value: number | undefined, digits = 0): string {
  if (value === undefined || value === null) return "–";
  return `${value.toFixed(digits)}%`;
}
