"use client";

// The Monitor tab while no device is bound (PRD FR-1): what binding gives you, and the
// two ways forward. The prototype has no way in for someone who already has an account
// and is not standing next to the monitor, so there is a sign-in link here.

import { useT } from "@/lib/i18n";
import { dataStore, nav, sessionStore } from "@/lib/state";
import { useStore } from "@/lib/store";

export function Onboard() {
  const t = useT();
  const session = useStore(sessionStore);
  const data = useStore(dataStore);

  return (
    <div className="nav-screen onboard">
      <div className="row" style={{ marginBottom: 6 }}>
        <button className="menu-btn" onClick={() => nav.drawer(true)} aria-label={t("dw_title")}>
          <span className="bars" />
        </button>
        {session ? (
          <span className="pill" title={session.email}>
            {t("app_signed_in_as", { email: session.email ?? "" })}
          </span>
        ) : null}
      </div>
      <div className="page-title">{t("ob_title")}</div>
      <div className="plant-hero">
        <div className="plant-emoji">🪴</div>
        <div className="plant-name">{t("ob_name")}</div>
        <span className="badge">{t("ob_badge")}</span>
      </div>
      <p className="slogan">{t("ob_slogan")}</p>
      <div className="card">
        <b>{t("ob_card_title")}</b>
        <div className="feat">
          <span className="ck">📡</span>
          <div>{t("ob_f1")}</div>
        </div>
        <div className="feat">
          <span className="ck">😊</span>
          <div>{t("ob_f2")}</div>
        </div>
        <div className="feat">
          <span className="ck">💧</span>
          <div>{t("ob_f3")}</div>
        </div>
        <div className="feat">
          <span className="ck">🩺</span>
          <div>{t("ob_f4")}</div>
        </div>
      </div>
      {data.error && session ? <div className="err">⚠️ {data.error}</div> : null}
      <button className="btn" onClick={() => nav.go("scan")}>
        {t("ob_btn")}
      </button>
      <button className="btn ghost" style={{ marginTop: 8 }} onClick={() => nav.tab("shop")}>
        {t("ob_buy")}
      </button>
      <p className="muted" style={{ textAlign: "center", marginTop: 6 }}>
        {t("ob_note")}
      </p>
      {!session ? (
        <div className="demo-link">
          <span onClick={() => nav.go("signin")}>{t("app_signin_have_account")}</span>
        </div>
      ) : null}
    </div>
  );
}
