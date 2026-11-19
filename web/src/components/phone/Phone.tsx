"use client";

// The phone: frame, status bar, the current screen, the three tabs (Monitor / Shop / Me,
// PRD section 3), the settings drawer, the language sheet, confirmations and toasts.

import { useEffect, useState } from "react";

import { setLanguage, setUnit, signOut, syncData } from "@/lib/actions";
import { api, errorText, unwrap } from "@/lib/api/client";
import { devStateStore, serverNowEstimate } from "@/lib/api/dev";
import type { BindResult } from "@/lib/api/types";
import { clearBundleCache, formatDate, LANGUAGES, loadBundle, useT } from "@/lib/i18n";
import { clearSession, configStore, confirmStore, dataStore, nav, navStore, prefsStore, type Screen, sessionStore, type Tab, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { Bind, BindOk } from "./screens/Bind";
import { DeviceScreen } from "./screens/DeviceScreen";
import { DiagnosisScreen } from "./screens/DiagnosisScreen";
import { HistoryScreen } from "./screens/HistoryScreen";
import { Home } from "./screens/Home";
import { Onboard } from "./screens/Onboard";
import { PlantEditor } from "./screens/PlantEditor";
import { EditProfile, PendingDeletion, Points, Profile } from "./screens/ProfileScreens";
import { ReportScreen } from "./screens/ReportScreen";
import { Scan } from "./screens/Scan";
import { Shop } from "./screens/Shop";
import { SignIn } from "./screens/SignIn";
import { Skeleton } from "./ui";

function Pushed({ screen }: { screen: Screen }) {
  switch (screen.id) {
    case "signin":
      return <SignIn />;
    case "scan":
      return <Scan />;
    case "bind":
      return <Bind serial={String(screen.params?.serial ?? "")} />;
    case "bind_ok":
      return <BindOk result={screen.params?.result as BindResult} />;
    case "device":
      return <DeviceScreen />;
    case "history":
      return <HistoryScreen />;
    case "diagnosis":
      return <DiagnosisScreen />;
    case "diag_report":
      return <ReportScreen id={String(screen.params?.id ?? "")} />;
    case "plant":
      return <PlantEditor />;
    case "edit_profile":
      return <EditProfile />;
    case "points":
      return <Points />;
  }
}

// PRD section 3: no bound device → onboarding; device bound → monitoring home. The
// binding state comes from the server (GET /home), never from local state (FR-1).
function MonitorRoot() {
  const session = useStore(sessionStore);
  const data = useStore(dataStore);
  if (session && !data.loaded) {
    return (
      <div className="nav-screen">
        <Skeleton lines={2} />
        <Skeleton lines={4} />
      </div>
    );
  }
  if (session && data.home?.binding_state === "bound") return <Home home={data.home} />;
  return <Onboard />;
}

function Clock() {
  const devState = useStore(devStateStore);
  const prefs = useStore(prefsStore);
  const [, setBeat] = useState(0);
  useEffect(() => {
    const timer = window.setInterval(() => setBeat((b) => b + 1), 5000);
    return () => window.clearInterval(timer);
  }, []);
  // The status bar shows the server's business time, so a moved clock is visible.
  const now = serverNowEstimate() ?? new Date();
  const shifted = (devState?.clock_offset_seconds ?? 0) > 0;
  return (
    <span title="server time">
      {new Intl.DateTimeFormat(prefs.lang === "zh" ? "zh-CN" : prefs.lang, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }).format(now)}
      {shifted ? " ⏩" : ""}
    </span>
  );
}

function Drawer() {
  const t = useT();
  const navState = useStore(navStore);
  const session = useStore(sessionStore);
  const prefs = useStore(prefsStore);
  const data = useStore(dataStore);
  const language = LANGUAGES.find((l) => l.code === prefs.lang)?.name ?? prefs.lang;
  const active = data.me?.user.status === "active";

  function requestDeletion() {
    nav.drawer(false);
    confirmStore.set({
      // How long the request can be withdrawn is server configuration (GET /app/config).
      text: t("app_delete_confirm", { days: configStore.get()?.limits.account_deletion_grace_days ?? 7 }),
      confirmLabel: t("dw_del"),
      cancelLabel: t("app_cancel"),
      danger: true,
      onConfirm: async () => {
        try {
          const status = await unwrap(api.POST("/me/deletion"));
          // The server ended every session, including this one.
          clearSession();
          toast(`${t("app_deletion_requested")} ${t("app_delete_pending", { date: formatDate(status.purge_after, prefs.lang) })}`);
        } catch (err) {
          toast(errorText(err));
        }
      },
    });
  }

  return (
    <>
      <div className={`drawer-overlay${navState.drawer ? " show" : ""}`} onClick={() => nav.drawer(false)} />
      <div className={`drawer${navState.drawer ? " show" : ""}`}>
        <h1>{t("dw_title")}</h1>
        <div className="dw-sec">{t("dw_sec")}</div>
        <div
          className="dw-row"
          onClick={() => {
            if (!session) nav.go("signin");
            else if (active) nav.go("edit_profile");
          }}
        >
          <span className="di">👤</span>
          <span className="ellipsis">{session ? (session.email ?? "") : t("app_signin")}</span>
        </div>
        <div className="dw-row" onClick={() => nav.langSheet(true)}>
          <span className="di">🌐</span>
          <span>{t("dw_lang")}</span>
          <span className="dv">{language} ›</span>
        </div>
        <div
          className="dw-row"
          onClick={() => {
            setUnit(prefs.unit === "celsius" ? "fahrenheit" : "celsius").catch((err) => toast(errorText(err)));
          }}
        >
          <span className="di">🌡️</span>
          <span>{t("dw_temp")}</span>
          <span className="dv">{prefs.unit === "celsius" ? "°C" : "°F"} ›</span>
        </div>
        {active ? (
          <div className="dw-row" onClick={() => nav.go(data.home?.binding_state === "bound" ? "device" : "scan")}>
            <span className="di">🪴</span>
            <span>{t("dw_dev")}</span>
            <span className="dv">›</span>
          </div>
        ) : null}
        <div
          className="dw-row"
          onClick={() => {
            // "Clear cache" drops the downloaded language packs and fetches them again.
            clearBundleCache();
            void loadBundle(prefs.lang, { force: true });
            void syncData();
            toast(t("t_cache"));
          }}
        >
          <span className="di">🗑️</span>
          <span>{t("dw_cache")}</span>
          <span className="dv">›</span>
        </div>
        {active ? (
          <div className="dw-row" onClick={requestDeletion}>
            <span className="di">🚫</span>
            <span>{t("dw_del")}</span>
            <span className="dv">›</span>
          </div>
        ) : null}
        {session ? (
          <button
            className="dw-signout"
            onClick={() => {
              nav.drawer(false);
              void signOut();
            }}
          >
            {t("signout")}
          </button>
        ) : null}
      </div>
    </>
  );
}

function LanguageSheet() {
  const t = useT();
  const navState = useStore(navStore);
  const prefs = useStore(prefsStore);
  if (!navState.langSheet) return null;
  return (
    <div className="sheet" onClick={() => nav.langSheet(false)}>
      <div className="sheet-card" onClick={(e) => e.stopPropagation()}>
        <div className="sheet-title">{t("lang_title")}</div>
        {LANGUAGES.map((l) => (
          <div
            key={l.code}
            className={`lang-opt${l.code === prefs.lang ? " on" : ""}`}
            onClick={() => {
              nav.langSheet(false);
              void setLanguage(l.code);
            }}
          >
            {l.name}
            <span className="ck">✓</span>
          </div>
        ))}
      </div>
    </div>
  );
}

function ConfirmSheet() {
  const request = useStore(confirmStore);
  const [busy, setBusy] = useState(false);
  if (!request) return null;
  return (
    <div className="sheet" onClick={() => !busy && confirmStore.set(null)}>
      <div className="sheet-card" onClick={(e) => e.stopPropagation()}>
        <p style={{ fontSize: 15, lineHeight: 1.5, marginBottom: 14 }}>{request.text}</p>
        <button
          className={`btn${request.danger ? " danger" : ""}`}
          disabled={busy}
          onClick={async () => {
            setBusy(true);
            try {
              await request.onConfirm();
            } finally {
              setBusy(false);
              confirmStore.set(null);
            }
          }}
        >
          {request.confirmLabel}
        </button>
        <button className="btn ghost" disabled={busy} onClick={() => confirmStore.set(null)}>
          {request.cancelLabel}
        </button>
      </div>
    </div>
  );
}

export function Phone() {
  const t = useT();
  const navState = useStore(navStore);
  const session = useStore(sessionStore);
  const data = useStore(dataStore);

  const pending = session && data.me?.user.status === "pending_deletion" ? data.me : null;
  const top = navState.stack[navState.stack.length - 1];

  const tabs: { id: Tab; icon: string; label: string }[] = [
    { id: "monitor", icon: "🌿", label: t("tab_monitor") },
    { id: "shop", icon: "🛒", label: t("tab_shop") },
    { id: "me", icon: "👤", label: t("tab_me") },
  ];

  let screen: React.ReactNode;
  if (pending) screen = <PendingDeletion me={pending} />;
  else if (top) screen = <Pushed screen={top} />;
  else if (navState.tab === "shop") screen = <Shop />;
  else if (navState.tab === "me") screen = <Profile />;
  else screen = <MonitorRoot />;

  return (
    <div className="phone">
      <div className="screen-wrap">
        <div className="statusbar">
          <Clock />
          <span className="ico">📶 🔋</span>
        </div>
        {/* key: a fresh scroll position for every screen */}
        <div key={pending ? "pending" : top ? `${top.id}:${navState.stack.length}` : navState.tab}>{screen}</div>
        {pending ? null : (
          <div className="tabbar">
            {tabs.map((tab) => (
              <div key={tab.id} className={`tab${navState.tab === tab.id ? " active" : ""}`} onClick={() => nav.tab(tab.id)}>
                <span className="ti">{tab.icon}</span>
                <span>{tab.label}</span>
              </div>
            ))}
          </div>
        )}
        <div className={`toast${navState.toast ? " show" : ""}`}>{navState.toast?.text}</div>
        <Drawer />
        <LanguageSheet />
        <ConfirmSheet />
      </div>
    </div>
  );
}
