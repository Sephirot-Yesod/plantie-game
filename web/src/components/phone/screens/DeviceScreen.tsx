"use client";

// Device management (PRD FR-5): details, rename (at most 20 characters), reporting
// interval (10/30/60 minutes), unbind. "Add a new device" is shown as a member feature
// only; this release binds one device per account.

import { useEffect, useState } from "react";

import { syncData } from "@/lib/actions";
import { api, errorText, singleLine, unwrap } from "@/lib/api/client";
import { formatDateTime, useT } from "@/lib/i18n";
import { useAsync, useRefreshKeys } from "@/lib/hooks";
import { syncRemote } from "@/lib/lab";
import { configStore, confirmStore, dataStore, nav, prefsStore, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { BackButton, ErrorLine, Seg, Skeleton, Title } from "../ui";


export function DeviceScreen() {
  const t = useT();
  const config = useStore(configStore);
  const prefs = useStore(prefsStore);
  const data = useStore(dataStore);
  const deviceId = data.home?.device?.id;
  const keys = useRefreshKeys();

  const device = useAsync(
    async () => (deviceId ? unwrap(api.GET("/devices/{device_id}", { params: { path: { device_id: deviceId } } })) : undefined),
    [deviceId, ...keys],
  );
  const [name, setName] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>(null);

  useEffect(() => {
    if (device.data) setName(device.data.name);
  }, [device.data?.name]); // eslint-disable-line react-hooks/exhaustive-deps

  if (!deviceId) {
    return (
      <div className="nav-screen">
        <BackButton />
        <Title>{t("dv_title")}</Title>
        <p className="muted">{t("app_device_none")}</p>
        <button className="btn" style={{ marginTop: 14 }} onClick={() => nav.replace("scan")}>
          {t("ob_btn")}
        </button>
      </div>
    );
  }

  const d = device.data;

  async function patch(body: { name?: string; report_interval_min?: 10 | 30 | 60 }) {
    setSaving(true);
    setError(null);
    try {
      await unwrap(api.PATCH("/devices/{device_id}", { params: { path: { device_id: deviceId! } }, body }));
      toast(t("t_saved"));
      await syncData();
      device.reload();
    } catch (err) {
      setError(err);
    } finally {
      setSaving(false);
    }
  }

  function unbind() {
    confirmStore.set({
      text: t("app_unbind_confirm"),
      confirmLabel: t("dv_unbind"),
      cancelLabel: t("app_cancel"),
      danger: true,
      onConfirm: async () => {
        try {
          await unwrap(api.DELETE("/devices/{device_id}", { params: { path: { device_id: deviceId! } } }));
          toast(t("app_unbound"));
          await syncData();
          void syncRemote();
          nav.home(); // the Monitor tab is back at onboarding (PRD FR-5)
        } catch (err) {
          toast(errorText(err));
        }
      },
    });
  }

  // Counted in Unicode code points, as the server counts; the limit is server configuration.
  const NAME_MAX = config?.limits.device_name_max_length ?? 20;
  const trimmed = singleLine(name);
  const tooLong = [...trimmed].length > NAME_MAX;

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("dv_title")}</Title>
      {!d ? (
        device.error ? (
          <ErrorLine error={device.error} />
        ) : (
          <Skeleton lines={4} />
        )
      ) : (
        <>
          <div className="card">
            <div className="row">
              <b>🌡️ {d.ble_name ?? d.serial}</b>
              <span className={`st ${d.online ? "st-ok" : "st-warn"}`}>{d.online ? t("dv_online") : t("app_offline")}</span>
            </div>
            <div className="kv">
              <span className="k">{t("dv_model")}</span>
              <span className="v">{d.model}</span>
            </div>
            <div className="kv">
              <span className="k">{t("app_serial_l")}</span>
              <span className="v">{d.serial}</span>
            </div>
            <div className="kv">
              <span className="k">{t("dv_batt")}</span>
              <span className="v">{d.battery_pct === undefined ? "–" : `${d.battery_pct}%`}</span>
            </div>
            <div className="kv">
              <span className="k">{t("dv_sig")}</span>
              <span className="v">
                {t(`app_signal_${["strong", "medium", "weak"].includes(d.signal) ? d.signal : "unknown"}`)}
                {d.rssi_dbm === undefined ? "" : ` · ${d.rssi_dbm} dBm`}
              </span>
            </div>
            <div className="kv">
              <span className="k">{t("dv_fw")}</span>
              <span className="v">
                {d.firmware_version ? `v${d.firmware_version}` : "–"}
                {d.firmware_version && !d.firmware_update_available ? ` · ${t("dv_fw_ok")}` : ""}
              </span>
            </div>
            <div className="kv">
              <span className="k">{t("app_last_seen_l")}</span>
              <span className="v">{formatDateTime(d.last_seen_at, prefs.lang)}</span>
            </div>
          </div>

          <div className="card">
            <div className="muted" style={{ marginBottom: 6 }}>
              {t("dv_rename")}
            </div>
            <div className="field" style={{ marginBottom: 4 }}>
              <input value={name} onChange={(e) => setName(e.target.value)} aria-label={t("dv_rename")} />
              <span className="muted" style={{ fontSize: 11, color: tooLong ? "var(--red)" : undefined }}>
                {[...trimmed].length}/{NAME_MAX}
              </span>
              <button className="act" disabled={saving || trimmed === "" || tooLong || trimmed === d.name} onClick={() => void patch({ name: trimmed })}>
                {t("g_save")}
              </button>
            </div>
            <div className="muted" style={{ margin: "12px 0 6px" }}>
              {t("dv_freq")}
            </div>
            <Seg
              value={d.report_interval_min}
              options={[10, 30, 60].map((m) => ({ value: m, label: t("app_interval", { minutes: m }) }))}
              onChange={(m) => void patch({ report_interval_min: m as 10 | 30 | 60 })}
            />
            {d.reported_interval_min !== undefined && d.reported_interval_min !== d.report_interval_min ? (
              <div className="muted" style={{ fontSize: 12 }}>
                {t("app_reported_interval", { minutes: d.reported_interval_min })}
              </div>
            ) : null}
            <ErrorLine error={error} />
            <div className="kv" style={{ cursor: "pointer" }} onClick={() => nav.go("plant")}>
              <span className="k">{t("dv_plants")}</span>
              <span className="v">{data.home?.plant?.name ?? "–"} ›</span>
            </div>
          </div>

          <button className="btn ghost" onClick={() => toast(t("t_adddev"))}>
            {t("dv_add")}
          </button>
          <button className="btn danger" onClick={unbind}>
            {t("dv_unbind")}
          </button>
          <p className="muted" style={{ marginTop: 10 }}>
            {t("dv_note")}
          </p>
        </>
      )}
    </div>
  );
}
