"use client";

// The plant profile. The prototype has no screen for it, yet the status emoji and the
// diagnosis depend on the plant's type: a plant starts with the generic profile at bind
// time and can be given a name, a location, a type and a watering reminder here.

import { useEffect, useState } from "react";

import { syncData } from "@/lib/actions";
import { api, singleLine, unwrap } from "@/lib/api/client";
import type { Band } from "@/lib/api/types";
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
  const species = useAsync(() => unwrap(api.GET("/species")), keys);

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

  const chosen = species.data?.items.find((s) => s.key === speciesKey);
  const range = (band: Band, temperature: boolean) =>
    temperature
      ? `${formatTemperature(band.ideal_min, prefs.unit, 0)}–${formatTemperature(band.ideal_max, prefs.unit, 0)}`
      : `${band.ideal_min}–${band.ideal_max}%`;

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>🌿 {t("app_plant_edit")}</Title>
      <ErrorLine error={plant.error ?? species.error} />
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
          <div className="field">
            <label htmlFor="pl-species">{t("app_plant_species_l")}</label>
            <select id="pl-species" value={speciesKey} onChange={(e) => setSpeciesKey(e.target.value)}>
              {(species.data?.items ?? [{ key: loaded.species_key, name: loaded.species_name }]).map((s) => (
                <option key={s.key} value={s.key}>
                  {s.name}
                </option>
              ))}
            </select>
          </div>
          {chosen ? (
            <div className="card" style={{ padding: 12 }}>
              <div className="muted" style={{ fontSize: 12 }}>
                {chosen.latin_name ? <i>{chosen.latin_name} · </i> : null}
                {t("app_ideal_ranges")}
              </div>
              <div className="row" style={{ fontSize: 13, marginTop: 6 }}>
                <span>🌡️ {range(chosen.temperature_c, true)}</span>
                <span>💧 {range(chosen.humidity_pct, false)}</span>
                <span>🌱 {range(chosen.soil_moisture_pct, false)}</span>
              </div>
            </div>
          ) : null}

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
