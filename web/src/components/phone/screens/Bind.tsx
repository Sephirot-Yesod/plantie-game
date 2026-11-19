"use client";

// Binding (PRD FR-1): verify the account with a code if nobody is signed in yet, then bind
// the device. The monitors are plantie's hardware: the app learns a unit's id while it sets
// the unit up over Bluetooth, the unit joins Wi-Fi and reports to the cloud, and then the
// app binds it by that id. Here the id comes from the Device Lab, and "joining Wi-Fi" is
// the Lab device sending its start-up message.

import { useState } from "react";

import { completeSignIn, syncData } from "@/lib/actions";
import { api, unwrap } from "@/lib/api/client";
import type { BindResult } from "@/lib/api/types";
import { useT } from "@/lib/i18n";
import { findDevice, powerOn, signalLevel, syncRemote } from "@/lib/lab";
import { nav, sessionStore } from "@/lib/state";
import { useStore } from "@/lib/store";

import { CodeFields, useCodeFlow } from "../CodeFlow";
import { BackButton, ErrorLine, Title } from "../ui";

export function Bind({ serial }: { serial: string }) {
  const t = useT();
  const session = useStore(sessionStore);
  const flow = useCodeFlow();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const device = findDevice(serial);

  async function submit() {
    if (!device) return;
    setBusy(true);
    setError(null);
    try {
      if (!sessionStore.get()) {
        const signedIn = await flow.verify();
        await completeSignIn(signedIn);
      }
      // The unit reports in; only one that has done so lately can be bound.
      await powerOn(device.serial);
      // (The claim code is ignored unless the server runs with DEVICE_BIND_PROOF=claim_code.)
      const result: BindResult = await unwrap(api.POST("/devices", { body: { serial: device.serial, claim_code: device.claim_code } }));
      await syncData();
      void syncRemote();
      nav.replace("bind_ok", { result });
    } catch (err) {
      // A wrong code is already shown by the code fields.
      if (sessionStore.get()) setError(err);
    } finally {
      setBusy(false);
    }
  }

  if (!device) {
    return (
      <div className="nav-screen">
        <BackButton />
        <Title>{t("bd_title")}</Title>
        <p className="muted">{t("app_no_devices_found")}</p>
      </div>
    );
  }

  const level = signalLevel(device.values.rssi_dbm);
  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("bd_title")}</Title>
      <p className="muted" style={{ marginBottom: 12 }}>
        {t("bd_intro")}
      </p>
      <div className="btndef">
        <div className="dot" />
        <div style={{ flex: 1, minWidth: 0 }}>
          <div style={{ fontWeight: 600 }}>{device.ble_name}</div>
          <div className="muted" style={{ fontSize: 12 }}>
            {t(`app_signal_${level}`)} · {t("app_battery", { pct: Math.round(device.values.battery_pct) })}
          </div>
        </div>
        <span className="badge">{t("bd_ready")}</span>
      </div>
      {session ? (
        <div className="muted" style={{ margin: "4px 2px 12px" }}>
          {t("app_signed_in_as", { email: session.email ?? "" })}
        </div>
      ) : (
        <div style={{ marginTop: 14 }}>
          <CodeFields flow={flow} />
        </div>
      )}
      <ErrorLine error={error} />
      <button className="btn" disabled={busy || (!session && !flow.ready)} onClick={() => void submit()}>
        {session ? t("app_connect") : t("bd_btn")}
      </button>
    </div>
  );
}

export function BindOk({ result }: { result: BindResult }) {
  const t = useT();
  return (
    <div className="nav-screen">
      <div className="ok-hero">
        <div className="ok-ring">✓</div>
        <Title center>{t("bo_title")}</Title>
        <div style={{ fontWeight: 700 }}>{t("app_connected", { name: result.device.ble_name ?? result.device.name })}</div>
        <div className="st st-ok" style={{ marginTop: 8, fontSize: 13 }}>
          {result.points_awarded > 0 ? t("app_bind_points", { points: result.points_awarded }) : t("app_bind_no_points")}
        </div>
        <p className="muted" style={{ marginTop: 10 }}>
          {t("bo_sub")}
        </p>
      </div>
      <button className="btn" onClick={() => nav.home()}>
        {t("bo_btn")}
      </button>
      <button
        className="btn ghost"
        onClick={() => {
          nav.home();
          nav.go("diagnosis");
        }}
      >
        {t("bo_dx")}
      </button>
    </div>
  );
}
