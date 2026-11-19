"use client";

// Passwordless sign-in as the PRD describes it (FR-1): an identifier, a six-digit code
// that can be requested again after 60 seconds, and a lock after five wrong codes. The
// rules live on the server; this only shows what the server says.

import { useEffect, useState } from "react";

import { api, ApiError, singleLine, unwrap } from "@/lib/api/client";
import { dev, type OutboxItem } from "@/lib/api/dev";
import type { Session } from "@/lib/api/types";
import { useT } from "@/lib/i18n";
import { toast } from "@/lib/state";

import { ErrorLine } from "./ui";

export interface CodeFlow {
  email: string;
  setEmail: (email: string) => void;
  code: string;
  setCode: (code: string) => void;
  challengeId: string | null;
  secondsLeft: number;
  sending: boolean;
  error: unknown;
  setError: (error: unknown) => void;
  send: () => Promise<void>;
  verify: () => Promise<Session>;
  ready: boolean; // a code can be submitted
}

export function useCodeFlow(): CodeFlow {
  const [email, setEmail] = useState("");
  const [code, setCode] = useState("");
  const [challengeId, setChallengeId] = useState<string | null>(null);
  const [resendAt, setResendAt] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (resendAt <= Date.now()) return;
    const timer = window.setInterval(() => setNow(Date.now()), 500);
    return () => window.clearInterval(timer);
  }, [resendAt]);

  const secondsLeft = Math.max(0, Math.ceil((resendAt - now) / 1000));

  async function send() {
    setSending(true);
    setError(null);
    try {
      const challenge = await unwrap(api.POST("/auth/code", { body: { channel: "email", identifier: singleLine(email) } }));
      setChallengeId(challenge.challenge_id);
      setCode("");
      setResendAt(Date.now() + challenge.resend_after_s * 1000);
      setNow(Date.now());
    } catch (err) {
      // otp_cooldown / otp_locked / rate_limited carry the seconds to wait.
      if (err instanceof ApiError && typeof err.params.retry_after_s === "number") {
        setResendAt(Date.now() + err.params.retry_after_s * 1000);
        setNow(Date.now());
      }
      setError(err);
    } finally {
      setSending(false);
    }
  }

  async function verify(): Promise<Session> {
    if (!challengeId) throw new Error("no code was requested");
    setError(null);
    try {
      return await unwrap(api.POST("/auth/verify", { body: { challenge_id: challengeId, code } }));
    } catch (err) {
      setError(err);
      throw err;
    }
  }

  return {
    email,
    setEmail,
    code,
    setCode,
    challengeId,
    secondsLeft,
    sending,
    error,
    setError,
    send,
    verify,
    ready: challengeId !== null && /^[0-9]{6}$/.test(code),
  };
}

export function CodeFields({ flow }: { flow: CodeFlow }) {
  const t = useT();

  // Test helper, not part of the app: reads the code the server "sent" from the developer
  // outbox, so a tester does not have to open Mailpit for every sign-in.
  async function fillFromOutbox() {
    try {
      const outbox = await dev<{ items: OutboxItem[] }>("GET", `/outbox?to=${encodeURIComponent(singleLine(flow.email).toLowerCase())}`);
      if (outbox.items.length === 0) {
        toast("Dev outbox: nothing was sent to this address since the server started");
        return;
      }
      flow.setCode(outbox.items[0].code);
    } catch (err) {
      flow.setError(err);
    }
  }

  return (
    <>
      <div className="field">
        <label htmlFor="cf-email">{t("app_email_l")}</label>
        <input
          id="cf-email"
          type="email"
          autoComplete="email"
          placeholder="you@example.com"
          value={flow.email}
          onChange={(e) => flow.setEmail(e.target.value)}
        />
      </div>
      <div className="field">
        <label htmlFor="cf-code">{t("bd_code_l")}</label>
        <input
          id="cf-code"
          inputMode="numeric"
          maxLength={6}
          placeholder="______"
          value={flow.code}
          onChange={(e) => flow.setCode(e.target.value.replace(/\D/g, ""))}
        />
        <button className="act" disabled={flow.sending || flow.secondsLeft > 0 || singleLine(flow.email) === ""} onClick={() => void flow.send()}>
          {flow.secondsLeft > 0 ? t("app_resend_in", { seconds: flow.secondsLeft }) : t("bd_sendcode")}
        </button>
      </div>
      {flow.challengeId ? (
        <>
          <div className="muted" style={{ fontSize: 12, margin: "0 2px 6px" }}>
            {t("app_code_sent_to", { target: singleLine(flow.email) })}
          </div>
          <div className="devnote" onClick={() => void fillFromOutbox()}>
            🧪 Test helper: fill in the code from the developer outbox
          </div>
        </>
      ) : null}
      <ErrorLine error={flow.error} />
    </>
  );
}
