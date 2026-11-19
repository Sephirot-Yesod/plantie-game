"use client";

// Sign-in for someone who already has an account (or wants one without binding first).
// Not in the prototype, where registration only happens inside the bind flow.

import { useState } from "react";

import { completeSignIn } from "@/lib/actions";
import { useT } from "@/lib/i18n";
import { nav } from "@/lib/state";

import { CodeFields, useCodeFlow } from "../CodeFlow";
import { BackButton, Title } from "../ui";

export function SignIn() {
  const t = useT();
  const flow = useCodeFlow();
  const [busy, setBusy] = useState(false);

  async function submit() {
    setBusy(true);
    try {
      const session = await flow.verify();
      await completeSignIn(session);
      nav.home();
    } catch {
      // shown by CodeFields
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>🔑 {t("app_signin")}</Title>
      <p className="muted" style={{ marginBottom: 12 }}>
        {t("app_signin_intro")}
      </p>
      <CodeFields flow={flow} />
      <button className="btn" disabled={!flow.ready || busy} onClick={() => void submit()}>
        {t("app_signin")}
      </button>
    </div>
  );
}
