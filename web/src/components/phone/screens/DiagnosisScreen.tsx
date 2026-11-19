"use client";

// AI diagnosis (PRD FR-4): the monthly free allowance, generating a report, the prompt to
// subscribe when the allowance is used up, and the records. Opening a past report never
// uses the allowance.

import { useRef, useState } from "react";

import { api, ApiError, unwrap } from "@/lib/api/client";
import type { DiagnosisSummary } from "@/lib/api/types";
import { formatDate, useT } from "@/lib/i18n";
import { useAsync, useRefreshKeys } from "@/lib/hooks";
import { bumpData, dataStore, nav, prefsStore, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { BackButton, ErrorLine, Title } from "../ui";

export function verdictClass(verdict: string): string {
  switch (verdict) {
    case "healthy":
      return "st-ok";
    case "fair":
    case "needs_attention":
      return "st-warn";
    case "at_risk":
      return "st-bad";
    default:
      return "st-gray";
  }
}

export function DiagnosisScreen() {
  const t = useT();
  const prefs = useStore(prefsStore);
  const data = useStore(dataStore);
  const plant = data.home?.plant;
  const keys = useRefreshKeys();

  const quota = useAsync(() => unwrap(api.GET("/diagnosis-quota")), keys);
  const reports = useAsync(() => unwrap(api.GET("/diagnoses", { params: { query: { limit: 20 } } })), keys);

  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [paywall, setPaywall] = useState<string | null>(null);
  // One Idempotency-Key per intent, not per HTTP attempt: if the connection drops after
  // the server created the report, the retry carries the same key and gets that report
  // back instead of spending a second diagnosis.
  const pendingKey = useRef<string | null>(null);

  async function generate() {
    if (!plant) return;
    setBusy(true);
    setError(null);
    setPaywall(null);
    pendingKey.current ??= crypto.randomUUID();
    try {
      const report = await unwrap(
        api.POST("/diagnoses", { params: { header: { "Idempotency-Key": pendingKey.current } }, body: { plant_id: plant.id } }),
      );
      pendingKey.current = null;
      bumpData();
      nav.go("diag_report", { id: report.id });
    } catch (err) {
      if (err instanceof ApiError) {
        pendingKey.current = null; // the server answered; a new tap is a new intent
        if (err.code === "diagnosis_quota_exhausted") {
          setPaywall(err.detail);
          quota.reload();
        } else {
          setError(err);
        }
      } else {
        setError(err); // network trouble: keep the key for the retry
      }
    } finally {
      setBusy(false);
    }
  }

  const q = quota.data ?? data.home?.diagnosis_quota;
  const exhausted = q ? !q.unlimited && q.remaining <= 0 : false;
  // The prompt to subscribe disappears the moment the allowance is back: membership was
  // granted (it applies at once), or a new month began.
  const showPaywall = q ? exhausted : paywall !== null;

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("hm_dx_t")}</Title>

      {plant ? (
        <div className="plant-hero">
          <div className="plant-emoji" style={{ fontSize: 56 }}>
            {data.home?.mood?.emoji ?? "🪴"}
          </div>
          <div className="plant-name">{plant.name}</div>
          <div className="muted" style={{ fontSize: 12 }}>
            {plant.species_name}
          </div>
        </div>
      ) : (
        <p className="muted" style={{ marginBottom: 12 }}>
          {t("app_device_none")}
        </p>
      )}

      <div className="card">
        <div className="row">
          <span className="muted" style={{ fontSize: 12 }}>
            {t("dh_hint")}
          </span>
          {q ? <span className="badge">{q.unlimited ? t("app_dx_unlimited") : t("app_dx_left", { count: q.remaining })}</span> : null}
        </div>
        {q && !q.unlimited ? (
          <div className="progress">
            <i style={{ width: `${q.limit > 0 ? Math.min(100, (q.used / q.limit) * 100) : 100}%` }} />
          </div>
        ) : null}
        <ErrorLine error={error ?? quota.error} />
        <button className="btn" style={{ marginTop: 8 }} disabled={busy || !plant} onClick={() => void generate()}>
          {busy ? t("app_dx_generating") : t("app_dx_generate")}
        </button>
      </div>

      {showPaywall ? (
        <div className="lockcard">
          <b>👑 {t("app_dx_quota_title")}</b>
          {paywall ? (
            <p className="muted" style={{ marginTop: 6 }}>
              {paywall}
            </p>
          ) : null}
          <button className="btn gold" style={{ marginTop: 10 }} onClick={() => toast(t("app_vip_soon"))}>
            {t("dx_up")}
          </button>
        </div>
      ) : null}

      <div className="sec-title">{t("dh_title")}</div>
      <ErrorLine error={reports.error} />
      {reports.data && reports.data.items.length === 0 ? <p className="muted">{t("app_dx_none")}</p> : null}
      {reports.data?.items.map((r: DiagnosisSummary) => (
        <div className="card" key={r.id} style={{ cursor: "pointer" }} onClick={() => nav.go("diag_report", { id: r.id })}>
          <div className="row">
            <b>
              {formatDate(r.created_at, prefs.lang)} · {r.plant_name}
            </b>
            <span className={`st ${verdictClass(r.verdict)}`}>{r.score}</span>
          </div>
          <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
            {r.verdict_text} ›
          </div>
        </div>
      ))}
    </div>
  );
}
