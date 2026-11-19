"use client";

// The monitoring home (PRD FR-2), drawn entirely from one call: GET /home. The status
// emoji, its title and the gauge labels arrive from the server already localized; this
// screen only lays them out and converts °C for display.

import { useState } from "react";

import { errorText } from "@/lib/api/client";
import type { Home as HomeData, MetricStatus } from "@/lib/api/types";
import { formatDateTime, formatPercent, formatTemperature, useT } from "@/lib/i18n";
import { findDevice, sendNow } from "@/lib/lab";
import { nav, prefsStore, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { levelColor } from "../ui";

function gaugeFill(m: MetricStatus): number {
  if (m.value === undefined) return 0;
  if (m.unit === "percent") return Math.max(4, Math.min(100, m.value));
  // Temperature: where the value sits between a little below "min" and a little above "max".
  const lo = m.range.min - 5;
  const hi = m.range.max + 5;
  return Math.max(4, Math.min(100, ((m.value - lo) / (hi - lo)) * 100));
}

function Gauge({ metric, unit }: { metric: MetricStatus; unit: string }) {
  const value =
    metric.value === undefined ? "–" : metric.unit === "celsius" ? formatTemperature(metric.value, unit, 0) : formatPercent(metric.value);
  return (
    <div className="gauge">
      <div className="gauge-ring" style={{ "--p": `${gaugeFill(metric)}%`, "--c": levelColor(metric.level) } as React.CSSProperties}>
        <span>{value}</span>
      </div>
      <div className="muted" style={{ fontSize: 11 }}>
        {metric.name}
      </div>
      <div style={{ color: levelColor(metric.level), fontWeight: 600 }}>{metric.label}</div>
    </div>
  );
}

export function Home({ home }: { home: HomeData }) {
  const t = useT();
  const prefs = useStore(prefsStore);
  const [syncing, setSyncing] = useState(false);
  const { device, plant, mood, latest_reading: latest, diagnosis_quota: quota, latest_diagnosis: lastDx } = home;

  // "Sync Sensor": the monitor sends its readings to the cloud by itself (it is plantie's
  // hardware), so the real app only has to load the home screen again. Here the button also
  // makes the Lab device take a sample first, with the values its sliders show.
  async function sync() {
    if (!device) return;
    if (!findDevice(device.serial)) {
      toast(t("app_sync_no_lab_device"));
      return;
    }
    setSyncing(true);
    try {
      await sendNow(device.serial, "app");
      toast(t("t_sync"));
    } catch (err) {
      toast(errorText(err));
    } finally {
      setSyncing(false);
    }
  }

  const plantLine = plant ? (plant.location ? `${plant.location} · ${plant.name}` : plant.name) : "";

  return (
    <div className="nav-screen">
      <div className="float-pts" onClick={() => nav.go("points")}>
        {t("app_points", { points: home.points_balance })}
      </div>
      <div className="row" style={{ justifyContent: "flex-start", paddingRight: 96 }}>
        <button className="menu-btn" onClick={() => nav.drawer(true)} aria-label={t("dw_title")}>
          <span className="bars" />
        </button>
        <span className="pill" title={device?.serial}>
          {t("app_bound", { name: device?.name ?? "" })}
        </span>
      </div>
      <div className="row" style={{ margin: "10px 0 0" }}>
        <div className="page-title" style={{ margin: 0 }}>
          {t("hm_title")}
        </div>
        <span>
          {device && !device.online ? (
            <span className="st st-warn" style={{ marginRight: 6 }}>
              {t("app_offline")}
            </span>
          ) : null}
          <span className="badge link" onClick={() => nav.go("device")}>
            {t("hm_manage")}
          </span>
        </span>
      </div>

      <div className="plant-hero" style={{ marginTop: 12, cursor: "pointer" }} onClick={() => nav.go("plant")}>
        <div className="plant-emoji">{mood?.emoji ?? "🪴"}</div>
        <div className="plant-name">{plantLine} ✏️</div>
        {mood ? (
          <span className={`st ${mood.severity === "critical" ? "st-bad" : mood.severity === "warning" ? "st-warn" : mood.state === "ok" ? "st-ok" : "st-gray"}`}>
            {mood.title}
          </span>
        ) : null}
        {plant ? (
          <div className="muted" style={{ fontSize: 11, marginTop: 4 }}>
            {plant.species_name}
          </div>
        ) : null}
      </div>

      <div className="gauge-row">
        {home.metrics.map((m) => (
          <Gauge key={m.key} metric={m} unit={prefs.unit} />
        ))}
      </div>
      <div className="muted" style={{ fontSize: 11, textAlign: "center", margin: "-6px 0 12px" }}>
        {latest ? t("app_last_data", { time: formatDateTime(latest.measured_at, prefs.lang) }) : t("app_no_data")}
      </div>

      <div className="card dx-card" onClick={() => nav.go("diagnosis")}>
        <div className="row">
          <b>{t("hm_dx_t")}</b>
          <span className="badge">{quota.unlimited ? t("app_dx_unlimited") : t("app_dx_left", { count: quota.remaining })}</span>
        </div>
        <p className="muted" style={{ marginTop: 6 }}>
          {/* Two server-made texts side by side: joined with a dash, because a full stop
              would be the wrong punctuation in Chinese. */}
          {lastDx ? `${lastDx.score} · ${lastDx.verdict_text} — ${lastDx.summary}` : t("app_dx_none")}
        </p>
      </div>

      <div className="card" style={{ cursor: "pointer" }} onClick={() => nav.go("history")}>
        <div className="row">
          <b>{t("hi_link_t")}</b>
          <span className="badge">{t("hi_link")}</span>
        </div>
      </div>

      <div className="card" style={{ cursor: "pointer" }} onClick={() => nav.go("plant")}>
        <div className="row">
          <b>{t("hm_water_t")}</b>
          <span className="pill">
            {plant?.watering_reminder.enabled ? t("app_watering_daily", { time: plant.watering_reminder.time_local }) : t("app_watering_off")}
          </span>
        </div>
        {plant?.watering_reminder.enabled && plant.watering_reminder.next_at ? (
          <p className="muted" style={{ marginTop: 6 }}>
            {t("app_watering_next", { time: formatDateTime(plant.watering_reminder.next_at, prefs.lang) })}
          </p>
        ) : null}
      </div>

      <button className="btn ghost" disabled={syncing} onClick={() => void sync()}>
        {t("hm_sync")}
      </button>
    </div>
  );
}
