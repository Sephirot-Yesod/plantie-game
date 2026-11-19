"use client";

// "Scanning" for monitors (PRD FR-1). There is no Bluetooth here: the devices found are
// the virtual ones of the Device Lab, with the signal and battery their sliders currently
// show. Like a real scan it also finds monitors that somebody has bound already; whether
// a monitor can be bound is the server's answer on the next screen.

import { useT } from "@/lib/i18n";
import { labStore, signalLevel } from "@/lib/lab";
import { nav, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { BackButton, Title } from "../ui";

export function Scan() {
  const t = useT();
  const nearby = useStore(labStore).devices;

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("sc_title")}</Title>
      <div className="radar">
        <div className="rd-ic">📡</div>
      </div>
      <p className="muted" style={{ textAlign: "center" }}>
        {t("sc_tip")}
      </p>
      <div className="card" style={{ marginTop: 14 }}>
        <b>{nearby.length > 0 ? t("app_found_n", { count: nearby.length }) : t("app_no_devices_found")}</b>
        {nearby.map((d) => {
          const level = signalLevel(d.values.rssi_dbm);
          return (
            <div key={d.serial} className="btndef tap" onClick={() => nav.go("bind", { serial: d.serial })}>
              <div className="dot" style={level === "weak" ? { background: "var(--sub)" } : undefined} />
              <div style={{ flex: 1, minWidth: 0 }}>
                <div style={{ fontWeight: 600 }}>{d.ble_name}</div>
                <div className="muted" style={{ fontSize: 12 }}>
                  {t(`app_signal_${level}`)} · {t("app_battery", { pct: Math.round(d.values.battery_pct) })}
                </div>
              </div>
              <span className="st st-ok">{t("bd_ready")}</span>
            </div>
          );
        })}
      </div>
      <button
        className="btn ghost"
        onClick={() => toast(t("t_rescan"))}
      >
        {t("sc_rescan")}
      </button>
      <div className="card" style={{ marginTop: 14 }}>
        <b>{t("sc_steps_t")}</b>
        <div className="feat">
          <span className="ck">1.</span>
          <div>{t("sc_s1")}</div>
        </div>
        <div className="feat">
          <span className="ck">2.</span>
          <div>{t("sc_s2")}</div>
        </div>
        <div className="feat">
          <span className="ck">3.</span>
          <div>{t("sc_s3")}</div>
        </div>
      </div>
    </div>
  );
}
