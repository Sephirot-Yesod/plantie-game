"use client";

// Plain building blocks for the side panels (Tailwind utilities; the phone has its own look).

import { type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactNode, useEffect, useState } from "react";

export function Panel({ title, intro, children }: { title: string; intro?: ReactNode; children: ReactNode }) {
  return (
    <div>
      <h1 className="text-2xl font-extrabold tracking-tight text-stone-800">{title}</h1>
      {intro ? <p className="mt-1 max-w-3xl text-sm leading-relaxed text-stone-600">{intro}</p> : null}
      <div className="mt-4 space-y-4">{children}</div>
    </div>
  );
}

export function Card({ title, aside, children }: { title?: ReactNode; aside?: ReactNode; children: ReactNode }) {
  return (
    <section className="rounded-2xl border border-stone-200 bg-white p-4 shadow-sm">
      {title || aside ? (
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          {title ? <h2 className="text-base font-bold text-stone-800">{title}</h2> : <span />}
          {aside}
        </div>
      ) : null}
      {children}
    </section>
  );
}

type Tone = "primary" | "plain" | "danger";

const tones: Record<Tone, string> = {
  primary: "bg-lime-600 text-white hover:bg-lime-700 border-lime-700",
  plain: "bg-white text-stone-700 hover:bg-stone-50 border-stone-300",
  danger: "bg-white text-red-600 hover:bg-red-50 border-red-300",
};

export function Button({ tone = "plain", className = "", ...props }: ButtonHTMLAttributes<HTMLButtonElement> & { tone?: Tone }) {
  return (
    <button
      type="button"
      {...props}
      className={`rounded-lg border px-3 py-1.5 text-sm font-semibold transition disabled:cursor-default disabled:opacity-40 ${tones[tone]} ${className}`}
    />
  );
}

// A destructive button that asks for a second click instead of opening a browser dialog
// (native confirm() dialogs freeze browser automation, which is how this tool is tested).
export function ConfirmButton({ children, confirmLabel = "Click again to confirm", onConfirm, disabled }: { children: ReactNode; confirmLabel?: string; onConfirm: () => void; disabled?: boolean }) {
  const [armed, setArmed] = useState(false);
  useEffect(() => {
    if (!armed) return;
    const timer = window.setTimeout(() => setArmed(false), 4000);
    return () => window.clearTimeout(timer);
  }, [armed]);
  return (
    <Button
      tone="danger"
      disabled={disabled}
      className={armed ? "!bg-red-600 !text-white" : ""}
      onClick={() => {
        if (!armed) {
          setArmed(true);
          return;
        }
        setArmed(false);
        onConfirm();
      }}
    >
      {armed ? confirmLabel : children}
    </Button>
  );
}

export function TextInput({ className = "", ...props }: InputHTMLAttributes<HTMLInputElement>) {
  return <input {...props} className={`rounded-lg border border-stone-300 bg-white px-2.5 py-1.5 text-sm outline-none focus:border-lime-600 ${className}`} />;
}

export function Chip({ tone = "gray", children }: { tone?: "gray" | "green" | "amber" | "red" | "violet"; children: ReactNode }) {
  const colors = {
    gray: "bg-stone-100 text-stone-600",
    green: "bg-lime-100 text-lime-800",
    amber: "bg-amber-100 text-amber-800",
    red: "bg-red-100 text-red-700",
    violet: "bg-violet-100 text-violet-800",
  };
  return <span className={`inline-flex items-center rounded-md px-2 py-0.5 text-xs font-semibold ${colors[tone]}`}>{children}</span>;
}

// Inline code. Short values stay on one line; pass `wrap` for long ones (keys, sentences).
export function Mono({ children, wrap }: { children: ReactNode; wrap?: boolean }) {
  return <code className={`rounded bg-stone-100 px-1.5 py-0.5 font-mono text-xs text-stone-700 ${wrap ? "break-all" : "whitespace-nowrap"}`}>{children}</code>;
}

// The outcome of the last action in a panel: green for done, red for an error.
export function Outcome({ value }: { value: { ok: boolean; text: string } | null }) {
  if (!value) return null;
  return (
    <div className={`mt-2 rounded-lg px-3 py-2 text-sm ${value.ok ? "bg-lime-50 text-lime-900" : "bg-red-50 text-red-700"}`}>
      {value.ok ? "✓ " : "⚠️ "}
      {value.text}
    </div>
  );
}
