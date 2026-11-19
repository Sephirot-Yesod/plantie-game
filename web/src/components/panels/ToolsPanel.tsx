"use client";

// Dev Tools: the server's developer endpoints, one card each. They replace what a test
// would otherwise wait for (time passing), need access to (the e-mail inbox) or cannot do
// yet (buy a subscription).

import { useEffect, useState } from "react";

import { errorText } from "@/lib/api/client";
import { dev, type DevState, devStateStore, forgetServerClock, loadDevState, type OutboxItem, serverNow } from "@/lib/api/dev";
import { baselineKeys, bundleStore, clearBundleCache, LANGUAGES, loadBundle, missingKeys, SEED } from "@/lib/i18n";
import { labStore } from "@/lib/lab";
import { bumpData, clearSession, dataStore, prefsStore, sessionStore } from "@/lib/state";
import { useStore } from "@/lib/store";

import { Button, Card, Chip, ConfirmButton, Mono, Outcome, Panel, TextInput } from "./kit";

type Result = { ok: boolean; text: string } | null;

function useAction(): [Result, boolean, (work: () => Promise<string>) => Promise<void>] {
  const [result, setResult] = useState<Result>(null);
  const [busy, setBusy] = useState(false);
  async function run(work: () => Promise<string>) {
    setBusy(true);
    try {
      setResult({ ok: true, text: await work() });
    } catch (err) {
      setResult({ ok: false, text: errorText(err) });
    } finally {
      setBusy(false);
    }
  }
  return [result, busy, run];
}

function formatSpan(seconds: number): string {
  if (seconds <= 0) return "none";
  const d = Math.floor(seconds / 86400);
  const h = Math.floor((seconds % 86400) / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  return [d ? `${d} d` : "", h ? `${h} h` : "", m ? `${m} min` : "", !d && !h && !m ? `${seconds} s` : ""].filter(Boolean).join(" ");
}

function ClockCard({ state }: { state: DevState | null }) {
  const [result, busy, run] = useAction();
  const [amount, setAmount] = useState(1);
  const [unit, setUnit] = useState(3600);

  // `how` completes the sentence "Moved the clock …".
  async function advance(seconds: number, how: string): Promise<string> {
    await dev("POST", "/clock/advance", { seconds });
    const next = await loadDevState();
    bumpData();
    return `Moved the clock ${how}. Server time is now ${next.server_time}.`;
  }

  // Seconds until the 1st of next month, 00:01, in this browser's time zone (which the
  // simulator keeps equal to the account's): the moment the monthly allowance resets.
  async function untilNextMonth(): Promise<number> {
    const now = await serverNow();
    const target = new Date(now.getFullYear(), now.getMonth() + 1, 1, 0, 1, 0);
    return Math.max(1, Math.ceil((target.getTime() - now.getTime()) / 1000));
  }

  const presets: { label: string; seconds: number }[] = [
    { label: "2 h 5 min", seconds: 7500 },
    { label: "1 day", seconds: 86400 },
    { label: "8 days", seconds: 8 * 86400 },
    { label: "31 days", seconds: 31 * 86400 },
  ];

  return (
    <Card title="Clock" aside={state ? <Chip tone={state.clock_offset_seconds > 0 ? "violet" : "gray"}>ahead by {formatSpan(state.clock_offset_seconds)}</Chip> : null}>
      <p className="text-sm text-stone-600">
        Moves the server&apos;s business clock forward (never back). Everything that is &quot;due&quot; follows it: code expiry, offline after two hours, the
        monthly diagnosis allowance, the 30-day retention after unbinding, the 7-day window of account deletion.
      </p>
      <div className="mt-3 flex flex-wrap items-center gap-2">
        {presets.map((p) => (
          <Button key={p.label} disabled={busy} onClick={() => void run(() => advance(p.seconds, `${p.label} ahead`))}>
            + {p.label}
          </Button>
        ))}
        <Button disabled={busy} onClick={() => void run(async () => advance(await untilNextMonth(), "to the 1st of next month"))}>
          → 1st of next month
        </Button>
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-2 text-sm">
        <TextInput type="number" min={1} className="w-20" value={amount} onChange={(e) => setAmount(Math.max(1, Number(e.target.value) || 1))} />
        <select className="rounded-lg border border-stone-300 bg-white px-2 py-1.5 text-sm" value={unit} onChange={(e) => setUnit(Number(e.target.value))}>
          <option value={1}>seconds</option>
          <option value={60}>minutes</option>
          <option value={3600}>hours</option>
          <option value={86400}>days</option>
        </select>
        <Button disabled={busy} onClick={() => void run(() => advance(amount * unit, `${formatSpan(amount * unit)} ahead`))}>
          Advance
        </Button>
      </div>
      <Outcome value={result} />
    </Card>
  );
}

function OutboxCard() {
  const session = useStore(sessionStore);
  const [address, setAddress] = useState("");
  const [items, setItems] = useState<OutboxItem[] | null>(null);
  const [result, busy, run] = useAction();

  useEffect(() => {
    if (session?.email && address === "") setAddress(session.email);
  }, [session?.email]); // eslint-disable-line react-hooks/exhaustive-deps

  return (
    <Card title="Sign-in codes (outbox)">
      <p className="text-sm text-stone-600">
        What the server sent since it started, newest first. Leave the address empty to see everything. E-mails also arrive in{" "}
        <a className="text-lime-700 underline" href="http://localhost:8425" target="_blank" rel="noreferrer">
          Mailpit
        </a>
        .
      </p>
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <TextInput className="w-72" placeholder="address (optional)" value={address} onChange={(e) => setAddress(e.target.value)} />
        <Button
          tone="primary"
          disabled={busy}
          onClick={() =>
            void run(async () => {
              const outbox = await dev<{ items: OutboxItem[] }>("GET", `/outbox?to=${encodeURIComponent(address.trim().toLowerCase())}`);
              setItems(outbox.items);
              return `${outbox.items.length} message${outbox.items.length === 1 ? "" : "s"}`;
            })
          }
        >
          Look up
        </Button>
      </div>
      {items && items.length > 0 ? (
        <table className="mt-3 w-full text-left text-sm">
          <tbody>
            {items.slice(0, 6).map((m, i) => (
              <tr key={i} className="border-t border-stone-100">
                <td className="py-1.5 pr-3 font-mono text-lg font-bold tracking-widest text-stone-800">{m.code}</td>
                <td className="py-1.5 pr-3 text-stone-600">{m.to}</td>
                <td className="py-1.5 pr-3 text-stone-500">{m.channel}</td>
                <td className="py-1.5 text-stone-400">{new Date(m.sent_at).toLocaleTimeString()}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : null}
      <Outcome value={result} />
    </Card>
  );
}

function MembershipCard() {
  const session = useStore(sessionStore);
  const data = useStore(dataStore);
  const [days, setDays] = useState(30);
  const [result, busy, run] = useAction();
  const membership = data.me?.membership;

  return (
    <Card
      title="Membership"
      aside={membership ? <Chip tone={membership.is_vip ? "amber" : "gray"}>{membership.is_vip ? `VIP until ${membership.vip_until ?? "no end"}` : "free"}</Chip> : null}
    >
      <p className="text-sm text-stone-600">
        Stands in for an App Store subscription until that milestone: grants or revokes VIP for the account signed in on the phone. Membership is read on
        every request, so it applies at once (unlimited diagnoses, the expert section of every report).
      </p>
      <div className="mt-3 flex flex-wrap items-center gap-2 text-sm">
        <TextInput type="number" min={1} max={3650} className="w-20" value={days} onChange={(e) => setDays(Math.max(1, Number(e.target.value) || 1))} />
        days
        <Button
          tone="primary"
          disabled={busy || !session}
          onClick={() =>
            void run(async () => {
              const granted = await dev<{ vip_until: string }>("POST", "/entitlements", { user_id: session!.userId, days });
              bumpData();
              return `VIP until ${granted.vip_until}`;
            })
          }
        >
          Grant VIP
        </Button>
        <Button
          disabled={busy || !session}
          onClick={() =>
            void run(async () => {
              const revoked = await dev<{ revoked: number }>("DELETE", `/entitlements?user_id=${session!.userId}`);
              bumpData();
              return `Revoked ${revoked.revoked} grant${revoked.revoked === 1 ? "" : "s"}`;
            })
          }
        >
          Revoke
        </Button>
        {!session ? <span className="text-stone-500">Sign in on the phone first.</span> : null}
      </div>
      <Outcome value={result} />
    </Card>
  );
}

function SweepCard({ state }: { state: DevState | null }) {
  const names = state?.sweeps ?? ["cleanup_auth", "ensure_partitions", "purge_accounts", "purge_plants"];
  const [name, setName] = useState("purge_accounts");
  const [result, busy, run] = useAction();
  return (
    <Card title="Background sweeps">
      <p className="text-sm text-stone-600">
        The server runs these on a timer. After moving the clock, run one now instead of waiting: <Mono>purge_plants</Mono> deletes the data of plants
        unbound longer than the retention period, <Mono>purge_accounts</Mono> erases accounts whose deletion window has passed.
      </p>
      <div className="mt-3 flex flex-wrap items-center gap-2">
        <select className="rounded-lg border border-stone-300 bg-white px-2 py-1.5 text-sm" value={name} onChange={(e) => setName(e.target.value)}>
          {names.map((n) => (
            <option key={n}>{n}</option>
          ))}
        </select>
        <Button
          tone="primary"
          disabled={busy}
          onClick={() =>
            void run(async () => {
              const done = await dev<{ summary: string }>("POST", `/sweeps/${encodeURIComponent(name)}/run`);
              bumpData();
              return `${name}: ${done.summary}`;
            })
          }
        >
          Run now
        </Button>
      </div>
      <Outcome value={result} />
    </Card>
  );
}

function TranslationsCard() {
  const prefs = useStore(prefsStore);
  const bundle = useStore(bundleStore);
  // Start with the phone's language (German when the phone is in English, where a deleted
  // key shows no difference) and a key whose text differs in every language.
  const [locale, setLocale] = useState(() => (prefsStore.get().lang === "en" ? "de" : prefsStore.get().lang));
  const [key, setKey] = useState("tab_me");
  const [result, busy, run] = useAction();
  // t() records misses in plain sets while rendering; poll them for display.
  const [counts, setCounts] = useState({ missing: [] as string[], baseline: [] as string[] });
  useEffect(() => {
    const read = () => setCounts({ missing: [...missingKeys].sort(), baseline: [...baselineKeys].sort() });
    read();
    const timer = window.setInterval(read, 1000);
    return () => window.clearInterval(timer);
  }, []);

  async function afterChange(): Promise<void> {
    clearBundleCache();
    await loadBundle(prefsStore.get().lang, { force: true });
  }

  const seedValue = SEED[locale]?.[key];
  const english = SEED.en[key];

  return (
    <Card
      title="Translations"
      aside={
        <span className="flex flex-wrap gap-1.5">
          <Chip tone={counts.missing.length ? "red" : "green"}>missing keys: {counts.missing.length}</Chip>
          <Chip tone={counts.baseline.length ? "amber" : "gray"}>from built-in baseline: {counts.baseline.length}</Chip>
          <Chip>
            {bundle.lang} · {bundle.source}
            {bundle.version ? ` · ${bundle.version.slice(0, 8)}` : ""}
          </Chip>
        </span>
      }
    >
      <p className="text-sm text-stone-600">
        The phone shows text from the language pack the backend delivers. Delete a key in one language to see the English fallback (the server merges
        every bundle over English, so the key never goes missing); restore puts the seed text back. &quot;Missing keys&quot; counts keys the phone asked
        for that exist nowhere and must stay 0.
      </p>
      <div className="mt-3 flex flex-wrap items-center gap-2 text-sm">
        <select className="rounded-lg border border-stone-300 bg-white px-2 py-1.5 text-sm" value={locale} onChange={(e) => setLocale(e.target.value)}>
          {LANGUAGES.map((l) => (
            <option key={l.code} value={l.code}>
              {l.name}
            </option>
          ))}
        </select>
        <TextInput className="w-56 font-mono" value={key} onChange={(e) => setKey(e.target.value.trim())} />
        <Button
          tone="danger"
          disabled={busy || !key}
          onClick={() =>
            void run(async () => {
              await dev("DELETE", `/i18n/${locale}/${encodeURIComponent(key)}`);
              await afterChange();
              return `Deleted ${key} in ${locale}. ${locale === prefs.lang ? "The phone now shows the English text." : `Switch the phone to ${locale} to see the English text.`}`;
            })
          }
        >
          Delete in {locale}
        </Button>
        <Button
          disabled={busy || !key || seedValue === undefined}
          onClick={() =>
            void run(async () => {
              await dev("PUT", `/i18n/${locale}/${encodeURIComponent(key)}`, { value: seedValue });
              await afterChange();
              return `Restored ${key} in ${locale}.`;
            })
          }
        >
          Restore
        </Button>
      </div>
      <div className="mt-2 space-y-0.5 text-sm text-stone-600">
        <div>
          Seed text ({locale}): {seedValue === undefined ? <i>not a seed key</i> : <Mono wrap>{seedValue}</Mono>}
        </div>
        <div>
          English: {english === undefined ? <i>–</i> : <Mono wrap>{english}</Mono>}
        </div>
        <div>
          On the phone now ({bundle.lang}): {bundle.messages[key] === undefined ? <i>not in the bundle</i> : <Mono wrap>{bundle.messages[key]}</Mono>}
        </div>
      </div>
      {counts.missing.length > 0 ? (
        <div className="mt-2 text-sm text-red-700">
          Missing: {counts.missing.map((k) => (
            <Mono key={k}>{k}</Mono>
          ))}
        </div>
      ) : null}
      <Outcome value={result} />
    </Card>
  );
}

export function ToolsPanel() {
  const state = useStore(devStateStore);
  const [result, busy, run] = useAction();

  useEffect(() => {
    void run(async () => {
      await loadDevState();
      return "Developer tools reachable.";
    });
    const timer = window.setInterval(() => void loadDevState().catch(() => undefined), 10_000);
    return () => window.clearInterval(timer);
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  const rows: [string, string][] = state
    ? [
        ["Server (business) time", state.server_time],
        ["Real time", state.real_time],
        ["Environment", state.environment],
        ["Scheduler in this process", state.scheduler_enabled ? "yes" : "no"],
        ["Free diagnoses per month", String(state.free_diagnoses)],
        ["Offline after", formatSpan(state.offline_after_s)],
        ["Retention after unbind", `${state.unbind_retention_days} days`],
        ["Account deletion window", `${state.deletion_grace_days} days`],
      ]
    : [];

  return (
    <Panel
      title="Dev Tools"
      intro={
        <>
          Calls <Mono>/dev/v1</Mono> on the server. These endpoints exist only in a server built with <Mono>-tags devtools</Mono> and started with{" "}
          <Mono>DEV_TOOLS_ENABLED=true</Mono>; the configuration refuses that in production.
        </>
      }
    >
      <Card
        title="Server"
        aside={
          <Button disabled={busy} onClick={() => void run(async () => `Server time ${(await loadDevState()).server_time}`)}>
            Refresh
          </Button>
        }
      >
        {state ? (
          <table className="w-full text-left text-sm">
            <tbody>
              {rows.map(([k, v]) => (
                <tr key={k} className="border-t border-stone-100 first:border-t-0">
                  <td className="py-1 pr-4 text-stone-500">{k}</td>
                  <td className="py-1 font-medium text-stone-800">{v}</td>
                </tr>
              ))}
            </tbody>
          </table>
        ) : null}
        {result && !result.ok ? <Outcome value={result} /> : null}
      </Card>

      <ClockCard state={state} />
      <OutboxCard />
      <MembershipCard />
      <SweepCard state={state} />
      <TranslationsCard />
      <ResetCard />
    </Panel>
  );
}

function ResetCard() {
  const [result, busy, run] = useAction();
  return (
    <Card title="Reset">
      <p className="text-sm text-stone-600">
        Empties everything users created on the server (accounts, devices, readings, reports) and puts the clock back. Translations and plant types stay.
        Also forgets this browser&apos;s session and virtual devices.
      </p>
      <div className="mt-3">
        <ConfirmButton
          disabled={busy}
          confirmLabel="Click again: delete all accounts, devices and readings"
          onConfirm={() =>
            void run(async () => {
              await dev("POST", "/reset");
              clearSession();
              labStore.set((s) => ({ ...s, devices: [], remote: {}, busy: {} }));
              forgetServerClock();
              await loadDevState();
              bumpData();
              return "Everything is reset.";
            })
          }
        >
          Reset everything
        </ConfirmButton>
      </div>
      <Outcome value={result} />
    </Card>
  );
}
