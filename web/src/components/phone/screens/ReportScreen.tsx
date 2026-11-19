"use client";

// One diagnosis report (PRD FR-4): overall score, the breakdown per dimension, care tips,
// the seven-day care plan, and the expert section. Every sentence is rendered by the
// server in the request's language, so switching language while this screen is open
// reloads the same report in the new language. The expert section is stored with every
// report and returned only while the reader is a member.

import { api, unwrap } from "@/lib/api/client";
import type { DiagnosisDimension } from "@/lib/api/types";
import { formatDate, formatDateTime, formatPercent, formatTemperature, useT } from "@/lib/i18n";
import { useAsync, useRefreshKeys } from "@/lib/hooks";
import { prefsStore, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { BackButton, ErrorLine, levelColor, Skeleton, Title } from "../ui";
import { verdictClass } from "./DiagnosisScreen";

const ICONS: Record<string, string> = { temperature: "🌡️", humidity: "💧", soil_moisture: "🌱", light: "☀️" };

function dimensionValue(d: DiagnosisDimension, unit: string): string {
  if (d.value === undefined) return "";
  return d.key === "temperature" ? formatTemperature(d.value, unit, 0) : formatPercent(d.value);
}

export function ReportScreen({ id }: { id: string }) {
  const t = useT();
  const prefs = useStore(prefsStore);
  const keys = useRefreshKeys();
  const report = useAsync(() => unwrap(api.GET("/diagnoses/{diagnosis_id}", { params: { path: { diagnosis_id: id } } })), [id, ...keys]);
  const r = report.data;

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("dr_title")}</Title>
      <ErrorLine error={report.error} />
      {!r ? (
        report.error ? null : (
          <Skeleton lines={6} />
        )
      ) : (
        <>
          <div className="card" style={{ textAlign: "center" }}>
            <div className="gauge-ring big" style={{ "--p": `${r.score}%`, marginBottom: 12 } as React.CSSProperties}>
              <span>{r.score}</span>
            </div>
            <div className="muted">{t("dr_score_l")}</div>
            <div className={`st ${verdictClass(r.verdict)}`} style={{ marginTop: 8 }}>
              {r.verdict_text}
            </div>
            <p style={{ marginTop: 10, fontSize: 14 }}>{r.summary}</p>
            {r.confidence_note ? (
              <p className="muted" style={{ marginTop: 6, fontSize: 12 }}>
                ℹ️ {r.confidence_note}
              </p>
            ) : null}
            <p className="muted" style={{ marginTop: 8, fontSize: 11 }}>
              {r.plant_name} · {r.species_name} · {formatDateTime(r.created_at, prefs.lang)}
              <br />
              {r.charged ? t("app_dx_charged") : t("app_dx_not_charged")}
            </p>
          </div>

          <div className="card">
            <b>{t("dr_dims_t")}</b>
            {r.dimensions.map((d) => (
              <div key={d.key} style={{ borderBottom: "1px solid var(--line)", padding: "10px 2px" }}>
                <div className="row">
                  <span className="muted">
                    {ICONS[d.key] ?? "•"} {d.name}
                  </span>
                  <span style={{ fontSize: 14 }}>
                    {dimensionValue(d, prefs.unit)}
                    {d.value !== undefined ? " · " : ""}
                    <span style={{ color: levelColor(d.status), fontWeight: 600 }}>{d.status_text}</span>
                  </span>
                </div>
                <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                  {d.text}
                </div>
              </div>
            ))}
          </div>

          <div className="card dx-card" style={{ cursor: "default" }}>
            <b>{t("dx_tips_t")}</b>
            <ul className="list">
              {r.tips.map((tip, i) => (
                <li key={i}>{tip}</li>
              ))}
            </ul>
          </div>

          <div className="card">
            <b>{t("dr_plan_t")}</b>
            {r.care_plan.map((day) => (
              <div className="kv" key={day.day} style={{ alignItems: "flex-start" }}>
                <span className="k">
                  {t("app_day", { day: day.day })}
                  <br />
                  <span style={{ fontSize: 11 }}>{formatDate(`${day.date}T12:00:00Z`, prefs.lang)}</span>
                </span>
                <span className="v">{day.tasks.join(" · ")}</span>
              </div>
            ))}
          </div>

          {r.expert.locked ? (
            <div className="lockcard">
              <b>{t("dr_vip_t")}</b>
              <p className="muted" style={{ marginTop: 6 }}>
                {t("app_expert_locked")}
              </p>
              <button className="btn gold" style={{ marginTop: 10 }} onClick={() => toast(t("app_vip_soon"))}>
                {t("dr_vip_btn")}
              </button>
            </div>
          ) : (
            <div className="card" style={{ border: "1.5px solid #f0c44c", background: "linear-gradient(160deg,#fff8e2,#ffefc2)" }}>
              <b>{t("dr_vip_t")}</b>
              {r.expert.sections.map((section) => (
                <div key={section.key} style={{ marginTop: 10 }}>
                  <div style={{ fontWeight: 700, fontSize: 14 }}>{section.title}</div>
                  <ul className="list">
                    {section.items.map((item, i) => (
                      <li key={i}>{item}</li>
                    ))}
                  </ul>
                </div>
              ))}
            </div>
          )}
        </>
      )}
    </div>
  );
}
