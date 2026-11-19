"use client";

// The Shop tab is a placeholder in the first pass: catalogue, cart, orders and payment are
// later milestones. It keeps the prototype's hero so the tab bar is complete.

import { useT } from "@/lib/i18n";

export function Shop() {
  const t = useT();
  return (
    <div className="nav-screen">
      <div className="page-title">{t("mall_title")}</div>
      <div className="mall-hero">
        <div className="mh-pic">🪴</div>
        <div className="mh-name">plantemoji {t("p1_name")}</div>
        <span className="mh-sub">{t("mh_sub")}</span>
        <div className="mh-feats">
          <span>{t("mh_f1")}</span>
          <span>{t("mh_f2")}</span>
          <span>{t("mh_f3")}</span>
          <span>{t("mh_f4")}</span>
        </div>
        <button className="btn" disabled>
          {t("mh_buy")}
        </button>
      </div>
      <div className="lockcard">
        <b>🚧 {t("app_shop_soon")}</b>
      </div>
    </div>
  );
}
