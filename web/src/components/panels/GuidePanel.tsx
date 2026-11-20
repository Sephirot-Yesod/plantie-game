"use client";

// The start page of the side panel: how to walk the PRD's acceptance journeys (section 9)
// with this simulator instead of an iPhone and a real monitor.

import Link from "next/link";
import type { ReactNode } from "react";

import { Card, Mono, Panel } from "./kit";

function Walk({ title, criterion, steps }: { title: string; criterion: string; steps: ReactNode[] }) {
  return (
    <Card title={title}>
      <p className="text-sm text-stone-500">{criterion}</p>
      <ol className="mt-2 list-decimal space-y-1 pl-5 text-sm leading-relaxed text-stone-700">
        {steps.map((step, i) => (
          <li key={i}>{step}</li>
        ))}
      </ol>
    </Card>
  );
}

const lab = (
  <Link className="font-semibold text-lime-700 underline" href="/lab">
    Device Lab
  </Link>
);
const tools = (
  <Link className="font-semibold text-lime-700 underline" href="/tools">
    Dev Tools
  </Link>
);

export function GuidePanel() {
  return (
    <Panel
      title="plantemoji simulator"
      intro={
        <>
          The phone on the left is a stand-in for the iOS app: every screen calls the same API the Swift app will use (<Mono>/api/v1</Mono>, see{" "}
          <Mono>server/api/openapi.yaml</Mono>). The {lab} stands in for the hardware, {tools} for e-mail, the App Store and the passing of time. Nothing
          here is mocked in the browser; if the server is down, the phone shows errors.
        </>
      }
    >
      <Walk
        title="1 · Fresh install → bind → +100 points → data on home"
        criterion="PRD acceptance #1. The whole flow takes well under three minutes."
        steps={[
          <>
            {lab}: <b>Create virtual device</b>.
          </>,
          <>
            Phone, Monitor tab: <b>Bind Device Now</b> → tap the device that was &quot;found&quot;.
          </>,
          <>
            Enter an e-mail address, <b>Send code</b>, then use the purple test helper to fill in the code (or read it in {tools}; a local setup also
            shows it in Mailpit, and the hosted site e-mails it to a real address) and press{" "}
            <b>Connect &amp; Register</b>.
          </>,
          <>The success screen shows +100 points. Enter plant home.</>,
          <>
            Press <b>Sync Sensor</b> on the phone, or <b>Send now</b> / <b>Auto-stream</b> in the {lab}: the gauges and the status emoji appear. Try the
            presets (dry soil, heat, …) and watch the emoji change.
          </>,
          <>
            Sign out (☰) and bind the same device again: with the same address it simply succeeds, without a second bonus; with another address the
            server refuses, because the device belongs to someone else.
          </>,
        ]}
      />
      <Walk
        title="2 · The sixth diagnosis is blocked; membership unlocks it"
        criterion="PRD acceptance #2. Until the App Store milestone a developer grant stands in for the purchase."
        steps={[
          <>With a bound device that has sent at least one reading: Home → AI Diagnosis → Generate diagnosis, five times.</>,
          <>The sixth attempt shows the subscription prompt (the API answers 402 diagnosis_quota_exhausted). Opening old reports still works.</>,
          <>
            {tools} → Membership → <b>Grant VIP</b>. Generate again: it works, the badge says unlimited, and every report (also the old ones) now shows
            the expert section.
          </>,
          <>
            Revoke VIP, then {tools} → Clock → <b>1st of next month</b>: the allowance is back at five.
          </>,
          <>
            {lab} → <b>Go offline</b>: the home screen shows Offline and a new diagnosis is refused (device_offline).
          </>,
        ]}
      />
      <Walk
        title="3 · Five languages, with English as the fallback"
        criterion="PRD acceptance #6. All copy comes from the backend's language packs."
        steps={[
          <>Phone: ☰ → Language. Switch through English, Deutsch, Français, Español and 中文. The change applies at once and survives a reload.</>,
          <>Open a diagnosis report and switch language: the same report is re-rendered by the server in the new language.</>,
          <>
            With the phone in Deutsch: {tools} → Translations → delete <Mono>tab_me</Mono> in Deutsch. The third tab now reads &quot;Me&quot; instead of
            &quot;Ich&quot; (the English text), and the &quot;missing keys&quot; counter stays at 0. Restore it.
          </>,
        ]}
      />
      <Walk
        title="4 · Unbinding and deleting the account clear the data"
        criterion="PRD acceptance #7 (data; push follows with the push milestone)."
        steps={[
          <>Home → Manage → Unbind this device. The Monitor tab is back at onboarding; history and reports are no longer readable.</>,
          <>
            Bind the same device again with the same account within 30 days and the plant with its history is back. Or: {tools} → Clock +31 days → run{" "}
            <Mono>purge_plants</Mono>, and it is gone for good.
          </>,
          <>
            ☰ → Delete Account. You are signed out everywhere. Sign in again: the app only offers <b>Keep my account</b> (the 7-day window). Withdraw.
          </>,
          <>
            Delete again, then {tools} → Clock +8 days → run <Mono>purge_accounts</Mono>. Signing in with the same address now creates a new, empty
            account.
          </>,
        ]}
      />
      <Walk
        title="5 · The monitor's face shows what the app shows"
        criterion="The hardware is plantie's: the monitor carries a small screen, the face, and the server keeps it up to date."
        steps={[
          <>
            {lab}, with a bound device: pick <b>Dry soil</b> and <b>Send now</b>. Within a second or two the black square in the device card shows the
            same emoji as the phone, and the line below says the display message was acknowledged.
          </>,
          <>
            Set <b>Monitor</b> to &quot;fails to write&quot; and send another preset: the server records that the monitor could not reach its face.
            With &quot;does not answer&quot; it publishes the message three times, a minute apart on the server&apos;s clock, and gives up.
          </>,
          <>
            Set <b>Power</b> to &quot;on battery&quot; and send: nothing is published now. The monitor reads its shadow document instead, and a few
            seconds later the server has seen the monitor&apos;s answer.
          </>,
          <>
            <b>Swap face</b> or untick <b>attached</b>, then send: a new face starts a new epoch at revision 1; without a face nothing is sent.
          </>,
          <>Unbind the device on the phone and send again: the monitor is nobody&apos;s, so there is nothing to show and nothing is sent.</>,
        ]}
      />
      <Card title="Good to know">
        <ul className="list-disc space-y-1 pl-5 text-sm leading-relaxed text-stone-700">
          <li>
            The phone&apos;s status bar shows the <b>server&apos;s</b> time; ⏩ means the clock was moved. {tools} → Reset puts everything back.
          </li>
          <li>Temperatures travel in °C; the °C/°F switch in ☰ is a display setting stored in the account.</li>
          <li>
            Access tokens last 30 minutes. Advancing the clock by more than that makes the next call refresh the session silently (watch the network
            tab: 401 token_expired → /auth/refresh → retry).
          </li>
          <li>The Shop tab, subscriptions, push and the message centre are later milestones.</li>
        </ul>
      </Card>
    </Panel>
  );
}
