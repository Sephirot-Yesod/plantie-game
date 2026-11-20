"use client";

// Everything interactive hangs below this component. It waits for the browser (the stores
// are filled from localStorage, which the server-rendered shell cannot see), then keeps
// the shared data in step with the server and runs the Lab's streaming timers.

import Link from "next/link";
import { usePathname } from "next/navigation";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { loadAppConfig, registerInstallation, syncData } from "@/lib/actions";
import { devStateStore, loadDevState } from "@/lib/api/dev";
import { loadBundle } from "@/lib/i18n";
import { hydrateLab, labStore, patchDevice, syncRemote } from "@/lib/lab";
import { reportNow } from "@/lib/monitor";
import { dataStore, hydrateState, prefsStore, sessionStore } from "@/lib/state";
import { useStore } from "@/lib/store";

import { Chip } from "./panels/kit";
import { Phone } from "./phone/Phone";

// Keeps /me and /home current: after sign-in or sign-out, whenever something bumped the
// data counter, and on the polling interval the server suggests (PRD FR-2: poll at the
// device's reporting frequency while the app is in the foreground).
function DataSync() {
  const session = useStore(sessionStore);
  const data = useStore(dataStore);

  useEffect(() => {
    void syncData();
  }, [session?.userId, data.tick]);

  const home = data.home;
  useEffect(() => {
    if (!session || !home) return;
    const timer = window.setTimeout(() => void syncData(), Math.max(15, home.refresh_after_s) * 1000);
    return () => window.clearTimeout(timer);
  }, [session, home]);

  return null;
}

// Sends a reading for every virtual device that is streaming, each at its own pace. It
// lives here (not in the Lab panel) so that streaming continues while another panel is open.
function LabRunner() {
  const nextAt = useRef<Record<string, number>>({});
  const inFlight = useRef(new Set<string>());

  useEffect(() => {
    const timer = window.setInterval(() => {
      for (const device of labStore.get().devices) {
        if (!device.streaming) {
          delete nextAt.current[device.serial];
          continue;
        }
        if (Date.now() < (nextAt.current[device.serial] ?? 0) || inFlight.current.has(device.serial)) continue;
        nextAt.current[device.serial] = Date.now() + device.streamEverySec * 1000;
        inFlight.current.add(device.serial);
        reportNow(device.serial)
          .catch(() => patchDevice(device.serial, { streaming: false })) // the card shows why
          .finally(() => inFlight.current.delete(device.serial));
      }
    }, 500);
    return () => window.clearInterval(timer);
  }, []);

  return null;
}

const PANELS = [
  { href: "/", label: "Guide" },
  { href: "/lab", label: "Device Lab" },
  { href: "/tools", label: "Dev Tools" },
];

function PanelNav() {
  const pathname = usePathname();
  const session = useStore(sessionStore);
  const devState = useStore(devStateStore);
  return (
    <div className="mb-5 flex flex-wrap items-center gap-2">
      <nav className="flex rounded-xl border border-stone-200 bg-white p-1 shadow-sm">
        {PANELS.map((p) => (
          <Link
            key={p.href}
            href={p.href}
            className={`rounded-lg px-3.5 py-1.5 text-sm font-semibold ${pathname === p.href ? "bg-lime-600 text-white" : "text-stone-600 hover:bg-stone-100"}`}
          >
            {p.label}
          </Link>
        ))}
      </nav>
      <span className="ml-auto flex flex-wrap items-center gap-1.5">
        {devState ? <Chip tone={devState.clock_offset_seconds > 0 ? "violet" : "gray"}>server {devState.server_time}</Chip> : <Chip tone="red">developer tools unreachable</Chip>}
        <Chip tone={session ? "green" : "gray"}>{session ? (session.email ?? "signed in") : "signed out"}</Chip>
      </span>
    </div>
  );
}

// Launch work happens once per page load, also under React's development double-mount.
let launched = false;

export function AppRoot({ children }: { children: ReactNode }) {
  const [ready, setReady] = useState(false);

  useEffect(() => {
    hydrateState();
    hydrateLab();
    setReady(true);
    if (launched) return;
    launched = true;
    void loadAppConfig();
    void loadBundle(prefsStore.get().lang);
    void registerInstallation();
    void loadDevState().catch(() => undefined);
    void syncRemote();
  }, []);

  if (!ready) {
    return <div className="flex min-h-screen items-center justify-center text-sm text-stone-500">Loading the simulator…</div>;
  }

  return (
    <>
      <DataSync />
      <LabRunner />
      <div className="mx-auto flex max-w-[1320px] flex-col items-center gap-8 px-4 py-6 lg:flex-row lg:items-start">
        <div className="lg:sticky lg:top-6">
          <Phone />
        </div>
        <main className="w-full min-w-0 flex-1 pb-10">
          <PanelNav />
          {children}
        </main>
      </div>
    </>
  );
}
