"use client";

// Small building blocks shared by the phone screens.

import type { ReactNode } from "react";

import { errorText } from "@/lib/api/client";
import { useT } from "@/lib/i18n";
import { nav } from "@/lib/state";

export function BackButton() {
  const t = useT();
  return (
    <button className="backbtn" onClick={() => nav.back()}>
      ‹ <span>{t("g_back")}</span>
    </button>
  );
}

export function Title({ children, center }: { children: ReactNode; center?: boolean }) {
  return (
    <div className="page-title" style={center ? { justifyContent: "center" } : undefined}>
      {children}
    </div>
  );
}

export function Toggle({ on, onChange }: { on: boolean; onChange: (on: boolean) => void }) {
  return (
    <div className={`sw${on ? " on" : ""}`} role="switch" aria-checked={on} onClick={() => onChange(!on)}>
      <i />
    </div>
  );
}

export function Seg<T extends string | number>({ value, options, onChange }: { value: T; options: { value: T; label: string }[]; onChange: (value: T) => void }) {
  return (
    <div className="seg">
      {options.map((o) => (
        <div key={String(o.value)} className={o.value === value ? "on" : ""} onClick={() => onChange(o.value)}>
          {o.label}
        </div>
      ))}
    </div>
  );
}

// An API failure, shown with the server's localized text.
export function ErrorLine({ error }: { error: unknown }) {
  if (!error) return null;
  return <div className="err">⚠️ {errorText(error)}</div>;
}

export function Loading() {
  const t = useT();
  return (
    <div className="muted" style={{ textAlign: "center", padding: "30px 0" }}>
      {t("app_loading")}
    </div>
  );
}

// The PRD asks for skeleton loading states on core screens (section 7, availability).
export function Skeleton({ lines = 3 }: { lines?: number }) {
  return (
    <div className="card" aria-busy="true">
      {Array.from({ length: lines }, (_, i) => (
        <div key={i} style={{ height: 14, borderRadius: 7, background: "#eef1ea", margin: "10px 0", width: `${90 - i * 18}%` }} />
      ))}
    </div>
  );
}

// Colours for the five threshold levels the server reports.
export function levelColor(level: string): string {
  switch (level) {
    case "ideal":
      return "var(--accent)";
    case "low":
    case "high":
      return "var(--gold)";
    case "critical_low":
    case "critical_high":
      return "var(--red)";
    default:
      return "var(--sub)";
  }
}
