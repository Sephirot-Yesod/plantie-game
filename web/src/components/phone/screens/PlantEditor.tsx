"use client";

// The plant profile. The prototype has no screen for it, yet the status emoji and the
// diagnosis depend on the plant's type: a plant starts with the generic profile at bind
// time and can be given a name, a location, a type and a watering reminder here.

import { useEffect, useState } from "react";

import { syncData } from "@/lib/actions";
import { api, singleLine, unwrap } from "@/lib/api/client";
import type { Band, Species } from "@/lib/api/types";
import { formatTemperature, useT } from "@/lib/i18n";
import { useAsync, useRefreshKeys } from "@/lib/hooks";
import { dataStore, nav, prefsStore, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { BackButton, ErrorLine, Skeleton, Title, Toggle } from "../ui";

export function PlantEditor() {
  const t = useT();
  const prefs = useStore(prefsStore);
  const data = useStore(dataStore);
  const plantId = data.home?.plant?.id;
  const keys = useRefreshKeys();

  const plant = useAsync(
    async () => (plantId ? unwrap(api.GET("/plants/{plant_id}", { params: { path: { plant_id: plantId } } })) : undefined),
    [plantId, ...keys],
  );

  // The plant types are plantie's catalogue, about 1,100 of them, so the picker searches
  // (GET /species?q=) instead of listing; the chosen type is loaded by its key.
  const [query, setQuery] = useState("");
  const [typed, setTyped] = useState("");
  useEffect(() => {
    const timer = window.setTimeout(() => setQuery(singleLine(typed)), 250); // not on every key stroke
    return () => window.clearTimeout(timer);
  }, [typed]);
  const matches = useAsync(
    async () => (query ? unwrap(api.GET("/species", { params: { query: { q: query, limit: 8 } } })) : undefined),
    [query, prefs.lang],
  );

  const [name, setName] = useState("");
  const [location, setLocation] = useState("");
  const [speciesKey, setSpeciesKey] = useState("generic");
  const [reminderOn, setReminderOn] = useState(true);
  const [reminderTime, setReminderTime] = useState("09:00");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const loaded = plant.data;
  useEffect(() => {
    if (!loaded) return;
    setName(loaded.name);
    setLocation(loaded.location ?? "");
    setSpeciesKey(loaded.species_key);
    setReminderOn(loaded.watering_reminder.enabled);
    setReminderTime(loaded.watering_reminder.time_local);
  }, [loaded?.id, loaded?.name, loaded?.location, loaded?.species_key, loaded?.watering_reminder.enabled, loaded?.watering_reminder.time_local]); // eslint-disable-line react-hooks/exhaustive-deps

  async function save() {
    if (!plantId) return;
    setBusy(true);
    setError(null);
    try {
      await unwrap(
        api.PATCH("/plants/{plant_id}", {
          params: { path: { plant_id: plantId } },
          body: {
            name: singleLine(name),
            location: singleLine(location), // empty clears it
            species_key: speciesKey,
            watering_reminder_enabled: reminderOn,
            watering_reminder_time: reminderTime,
          },
        }),
      );
      await syncData();
      toast(t("t_saved"));
      nav.back();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  const chosenType = useAsync<Species | undefined>(
    async () => unwrap(api.GET("/species/{species_key}", { params: { path: { species_key: speciesKey } } })),
    [speciesKey, prefs.lang],
  );
  const chosen = chosenType.data?.key === speciesKey ? chosenType.data : undefined;
  const range = (band: Band, temperature: boolean) =>
    temperature
      ? `${formatTemperature(band.ideal_min, prefs.unit, 0)}–${formatTemperature(band.ideal_max, prefs.unit, 0)}`
      : `${band.ideal_min}–${band.ideal_max}%`;

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>🌿 {t("app_plant_edit")}</Title>
      <ErrorLine error={plant.error ?? chosenType.error} />
      {!loaded ? (
        plant.error ? null : (
          <Skeleton lines={4} />
        )
      ) : (
        <>
          <div className="field">
            <label htmlFor="pl-name">{t("app_plant_name_l")}</label>
            <input id="pl-name" maxLength={30} value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="field">
            <label htmlFor="pl-loc">{t("app_plant_location_l")}</label>
            <input id="pl-loc" maxLength={30} value={location} onChange={(e) => setLocation(e.target.value)} />
          </div>
          {/* The plant type: what is chosen now, then a search box and its results. (A .field
              is one line with a label and an input, so these are siblings, not one field.) */}
          <div className="card" style={{ padding: 12, marginBottom: 10 }}>
            <div className="muted" style={{ fontSize: 12, marginBottom: 4 }}>
              {t("app_plant_species_l")}
            </div>
            <b>{chosen?.name ?? (speciesKey === loaded.species_key ? loaded.species_name : "…")}</b>
            {chosen?.latin_name && chosen.latin_name !== chosen.name ? (
              <i className="muted" style={{ fontSize: 12 }}>
                {" "}
                · {chosen.latin_name}
                {chosen.rank === "genus" ? ` (${t("app_species_genus")})` : ""}
              </i>
            ) : null}
            {chosen ? (
              <>
                <div className="row" style={{ fontSize: 13, marginTop: 6 }}>
                  <span>🌡️ {range(chosen.temperature_c, true)}</span>
                  <span>💧 {range(chosen.humidity_pct, false)}</span>
                  <span>🌱 {range(chosen.soil_moisture_pct, false)}</span>
                </div>
                <div className="muted" style={{ fontSize: 11, marginTop: 4 }}>
                  {t("app_species_estimate")}
                </div>
              </>
            ) : null}
          </div>
          <div className="field">
            <label htmlFor="pl-species" style={{ minWidth: 0 }}>
              🔎
            </label>
            <input id="pl-species" type="search" maxLength={60} placeholder={t("app_species_search")} value={typed} onChange={(e) => setTyped(e.target.value)} />
          </div>
          {query && matches.data ? (
            <div className="card" style={{ padding: 4, marginBottom: 10 }}>
              {matches.data.items.length === 0 ? (
                <div className="muted" style={{ fontSize: 12, padding: 8 }}>
                  {t("app_species_none")}
                </div>
              ) : (
                matches.data.items.map((s) => (
                  <button
                    key={s.key}
                    type="button"
                    className="species-option"
                    onClick={() => {
                      setSpeciesKey(s.key);
                      setTyped("");
                      setQuery("");
                    }}
                  >
                    <span>{s.name}</span>
                    {s.latin_name && s.latin_name !== s.name ? <i className="muted"> · {s.latin_name}</i> : null}
                  </button>
                ))
              )}
            </div>
          ) : null}
          <ErrorLine error={matches.error} />

          <div className="card">
            <div className="row">
              <b>{t("hm_water_t")}</b>
              <Toggle on={reminderOn} onChange={setReminderOn} />
            </div>
            {reminderOn ? (
              <div className="field" style={{ margin: "10px 0 0" }}>
                <label htmlFor="pl-time">{t("app_watering_time_l")}</label>
                <input id="pl-time" type="time" value={reminderTime} onChange={(e) => setReminderTime(e.target.value || "09:00")} />
              </div>
            ) : null}
          </div>

          <ErrorLine error={error} />
          <button className="btn" disabled={busy || singleLine(name) === ""} onClick={() => void save()}>
            {t("g_save")}
          </button>
        </>
      )}
    </div>
  );
}
