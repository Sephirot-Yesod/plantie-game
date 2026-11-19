// What the "app" does besides showing screens: register the install, sign in and out,
// load the two views most screens build on (/me and /home), change language and unit.

import { api, errorText, unwrap } from "./api/client";
import { noteServerTime } from "./api/dev";
import type { Home, Me, Session, TemperatureUnit } from "./api/types";
import { loadBundle } from "./i18n";
import { bumpData, clearSession, configStore, dataStore, prefsStore, sessionStore } from "./state";

export const SIMULATOR_VERSION = "sim-0.1.0";

export function browserTimeZone(): string {
  return Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
}

// GET /app/config: the first call of every launch. The limits in it are server
// configuration (name length, picture size, how long a deletion can be withdrawn, ...), so
// the app reads them instead of carrying its own copies.
export async function loadAppConfig(): Promise<void> {
  try {
    const config = await unwrap(api.GET("/app/config"));
    noteServerTime(config.server_time);
    configStore.set(config);
  } catch (err) {
    console.warn("loading the app configuration failed; using the documented defaults", err);
  }
}

// PUT /installations/{id}: on every launch and after sign-in, as the contract asks. A new
// account takes its language and time zone from this record.
export async function registerInstallation(): Promise<void> {
  const prefs = prefsStore.get();
  if (!prefs.installationId) return;
  try {
    await unwrap(
      api.PUT("/installations/{installation_id}", {
        params: { path: { installation_id: prefs.installationId } },
        body: { platform: "web", app_version: SIMULATOR_VERSION, locale: prefs.lang, timezone: browserTimeZone() },
      }),
    );
  } catch (err) {
    // Never the account's fault: the server accepts this call with an expired token (as
    // an anonymous one) and while a deletion is pending. What is left is the network.
    console.warn("registering the installation failed", err);
  }
}

export async function refreshMe(): Promise<Me | null> {
  if (!sessionStore.get()) {
    dataStore.set((d) => ({ ...d, me: null, home: null }));
    return null;
  }
  const me = await unwrap(api.GET("/me"));
  dataStore.set((d) => ({ ...d, me }));
  // When signed in, the account's unit is the truth (it may have been changed elsewhere).
  if (prefsStore.get().unit !== me.user.temperature_unit) {
    prefsStore.set((p) => ({ ...p, unit: me.user.temperature_unit }));
  }
  // Keep the account's time zone in step with the device, as the app should on launch:
  // the monthly allowance and the history's day buckets are cut in the account's zone.
  const zone = browserTimeZone();
  if (me.user.status === "active" && me.user.timezone !== zone) {
    try {
      const updated = await unwrap(api.PATCH("/me", { body: { timezone: zone } }));
      dataStore.set((d) => ({ ...d, me: updated }));
      return updated;
    } catch (err) {
      console.warn("updating the account time zone failed", err);
    }
  }
  return me;
}

export async function refreshHome(): Promise<Home | null> {
  const me = dataStore.get().me;
  if (!sessionStore.get() || !me || me.user.status !== "active") {
    dataStore.set((d) => ({ ...d, home: null }));
    return null;
  }
  const home = await unwrap(api.GET("/home"));
  noteServerTime(home.server_time);
  dataStore.set((d) => ({ ...d, home }));
  return home;
}

// Loads /me and then /home and records whether that worked. Called on launch, after
// sign-in and whenever something changed on the server (see bumpData).
export async function syncData(): Promise<void> {
  if (!sessionStore.get()) {
    dataStore.set((d) => ({ ...d, me: null, home: null, loaded: true, error: null }));
    return;
  }
  try {
    await refreshMe();
    await refreshHome();
    dataStore.set((d) => ({ ...d, loaded: true, error: null }));
  } catch (err) {
    dataStore.set((d) => ({ ...d, loaded: true, error: errorText(err) }));
  }
}

// Called with the answer of POST /auth/verify.
export async function completeSignIn(session: Session): Promise<void> {
  // "Not loaded yet": the Monitor tab shows its skeleton until /me and /home answered.
  dataStore.set((d) => ({ ...d, me: null, home: null, loaded: false, error: null }));
  sessionStore.set({
    accessToken: session.tokens.access_token,
    refreshToken: session.tokens.refresh_token,
    userId: session.user.id,
    email: session.user.email ?? session.user.phone,
  });
  // A returning user gets the language stored in the account; a new account was just
  // created with this install's language, so there is nothing to switch.
  if (!session.is_new_user && session.user.language !== prefsStore.get().lang) {
    prefsStore.set((p) => ({ ...p, lang: session.user.language }));
    void loadBundle(session.user.language);
  }
  prefsStore.set((p) => ({ ...p, unit: session.user.temperature_unit }));
  await registerInstallation();
  await syncData();
}

export async function signOut(): Promise<void> {
  try {
    await unwrap(api.POST("/auth/logout"));
  } catch (err) {
    console.warn("logout call failed; forgetting the session locally anyway", err);
  }
  clearSession();
}

// PRD FR-11: a language change takes effect immediately and persists. Locally at once;
// the account is updated in the background so that server-initiated text (later: push
// notifications) follows.
export async function setLanguage(lang: string): Promise<void> {
  prefsStore.set((p) => ({ ...p, lang }));
  const bundle = loadBundle(lang);
  if (sessionStore.get() && dataStore.get().me?.user.status === "active") {
    try {
      const me = await unwrap(api.PATCH("/me", { body: { language: lang } }));
      dataStore.set((d) => ({ ...d, me }));
    } catch (err) {
      console.warn("saving the language to the account failed", err);
    }
  }
  void registerInstallation();
  await bundle;
  bumpData(); // screens re-fetch: statuses and reports arrive localized from the API
}

export async function setUnit(unit: TemperatureUnit): Promise<void> {
  prefsStore.set((p) => ({ ...p, unit }));
  if (sessionStore.get() && dataStore.get().me?.user.status === "active") {
    const me = await unwrap(api.PATCH("/me", { body: { temperature_unit: unit } }));
    dataStore.set((d) => ({ ...d, me }));
    bumpData(); // report text contains temperatures rendered in the account's unit
  }
}
