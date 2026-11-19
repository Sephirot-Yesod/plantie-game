"use client";

// Data history (PRD FR-3): 24 h / 7 d / 30 d, a line per metric with average and peaks,
// and the list of recent readings. The server does the bucketing (10 minutes, hours,
// calendar days in the given time zone); this screen only draws.

import { useState } from "react";

import { browserTimeZone } from "@/lib/actions";
import { api, unwrap } from "@/lib/api/client";
import type { History, HistoryBucket, HistoryStats } from "@/lib/api/types";
import { formatDateTime, formatPercent, formatTemperature, useT } from "@/lib/i18n";
import { useAsync, useRefreshKeys } from "@/lib/hooks";
import { dataStore, prefsStore } from "@/lib/state";
import { useStore } from "@/lib/store";

import { type ChartPoint, LineChart } from "../LineChart";
import { BackButton, ErrorLine, Seg, Skeleton, Title } from "../ui";

type Range = "24h" | "7d" | "30d";
type Metric = "temperature" | "humidity" | "soil_moisture";

const COLORS: Record<Metric, string> = { temperature: "#8fbf4d", humidity: "#6fa8dc", soil_moisture: "#e0a100" };
const BUCKET_MS: Record<string, number> = { "10min": 600_000, hour: 3_600_000, day: 86_400_000 };

function series(history: History, metric: Metric, convert: (v: number) => number): ChartPoint[] {
  const out: ChartPoint[] = [];
  for (const b of history.buckets) {
    const bucket = b as HistoryBucket & Record<string, number | string | undefined>;
    const avg = bucket[`${metric}_avg`];
    const min = bucket[`${metric}_min`];
    const max = bucket[`${metric}_max`];
    if (typeof avg !== "number") continue;
    out.push({
      t: Date.parse(b.start),
      avg: convert(avg),
      min: convert(typeof min === "number" ? min : avg),
      max: convert(typeof max === "number" ? max : avg),
    });
  }
  return out;
}

function stat(stats: HistoryStats, metric: Metric, which: "avg" | "min" | "max"): number | undefined {
  const value = (stats as HistoryStats & Record<string, number | undefined>)[`${metric}_${which}`];
  return typeof value === "number" ? value : undefined;
}

export function HistoryScreen() {
  const t = useT();
  const prefs = useStore(prefsStore);
  const data = useStore(dataStore);
  const plantId = data.home?.plant?.id;
  // The home card that leads here says "Last 7 days", so that is the range it opens with.
  const [range, setRange] = useState<Range>("7d");
  const keys = useRefreshKeys();

  const history = useAsync(
    async () =>
      plantId
        ? unwrap(api.GET("/plants/{plant_id}/history", { params: { path: { plant_id: plantId }, query: { range, tz: browserTimeZone() } } }))
        : undefined,
    [plantId, range, ...keys],
  );
  const records = useAsync(
    async () => (plantId ? unwrap(api.GET("/plants/{plant_id}/readings", { params: { path: { plant_id: plantId }, query: { limit: 12 } } })) : undefined),
    [plantId, ...keys],
  );

  const fahrenheit = prefs.unit === "fahrenheit";
  const toDisplay = (c: number) => (fahrenheit ? (c * 9) / 5 + 32 : c);
  const metrics: { key: Metric; label: string; convert: (v: number) => number; format: (v: number | undefined) => string }[] = [
    {
      key: "temperature",
      label: fahrenheit ? t("app_hi_temp_f") : t("hi_temp"),
      convert: toDisplay,
      format: (v) => (v === undefined ? "–" : `${v.toFixed(1)}°`),
    },
    { key: "humidity", label: t("hi_hum"), convert: (v) => v, format: (v) => formatPercent(v) },
    { key: "soil_moisture", label: t("hi_soil_l"), convert: (v) => v, format: (v) => formatPercent(v) },
  ];
  const h = history.data;
  // The edges of the time axis: a time of day for the last 24 hours, otherwise the day.
  const edge = (iso: string) =>
    formatDateTime(iso, prefs.lang, range === "24h" ? { weekday: "short", hour: "2-digit", minute: "2-digit" } : { month: "short", day: "numeric" });

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("hi_title")}</Title>
      <Seg
        value={range}
        options={[
          { value: "24h" as Range, label: t("hi_seg1") },
          { value: "7d" as Range, label: t("hi_seg2") },
          { value: "30d" as Range, label: t("hi_seg3") },
        ]}
        onChange={setRange}
      />
      <ErrorLine error={history.error} />
      {!h ? (
        history.error ? null : (
          <Skeleton lines={5} />
        )
      ) : (
        metrics.map((m) => {
          const points = series(h, m.key, m.convert);
          const avg = stat(h.stats, m.key, "avg");
          const min = stat(h.stats, m.key, "min");
          const max = stat(h.stats, m.key, "max");
          const show = (v: number | undefined) => m.format(v === undefined ? undefined : m.convert(v));
          return (
            <div className="card" key={m.key}>
              <div className="chart-leg" style={{ margin: "0 0 6px" }}>
                <span>
                  <b style={{ background: COLORS[m.key] }} />
                  {m.label}
                </span>
              </div>
              <LineChart
                points={points}
                from={Date.parse(h.from)}
                to={Date.parse(h.to)}
                bucketMs={BUCKET_MS[h.unit] ?? 3_600_000}
                color={COLORS[m.key]}
                format={(v) => m.format(v)}
                xLabels={[edge(h.from), edge(h.to)]}
              />
              {points.length === 0 ? (
                <div className="muted" style={{ fontSize: 12 }}>
                  {t("app_no_data")}
                </div>
              ) : (
                <div className="row" style={{ fontSize: 12, marginTop: 4 }}>
                  <span>
                    <span className="muted" style={{ fontSize: 12 }}>
                      {t("app_stats_avg")}
                    </span>{" "}
                    <b>{show(avg)}</b>
                  </span>
                  <span>
                    <span className="muted" style={{ fontSize: 12 }}>
                      {t("app_stats_min")}
                    </span>{" "}
                    <b>{show(min)}</b>
                  </span>
                  <span>
                    <span className="muted" style={{ fontSize: 12 }}>
                      {t("app_stats_max")}
                    </span>{" "}
                    <b>{show(max)}</b>
                  </span>
                </div>
              )}
            </div>
          );
        })
      )}
      {h ? (
        <div className="muted" style={{ fontSize: 11, margin: "-6px 2px 12px" }}>
          {t("app_samples", { count: h.stats.samples })} · {h.tz}
        </div>
      ) : null}

      <div className="card">
        <b>{t("hi_records")}</b>
        <ErrorLine error={records.error} />
        {records.data && records.data.items.length === 0 ? (
          <div className="muted" style={{ marginTop: 6 }}>
            {t("app_no_data")}
          </div>
        ) : null}
        {records.data?.items.map((r) => (
          <div className="kv" key={r.measured_at}>
            <span className="k">{formatDateTime(r.measured_at, prefs.lang, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })}</span>
            <span className="v">
              {formatTemperature(r.temperature_c, prefs.unit)} · {formatPercent(r.humidity_pct)} · {formatPercent(r.soil_moisture_pct)} {t("hi_soil_l2")}
            </span>
          </div>
        ))}
      </div>
    </div>
  );
}
