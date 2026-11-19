"use client";

// The "Me" tab and what hangs off it: profile editing (avatar + nickname, PRD FR-12) and
// the points screen (PRD FR-8: balance, rules, earned/spent history).

import { useEffect, useRef, useState } from "react";

import { refreshMe, syncData } from "@/lib/actions";
import { api, errorText, rawCall, singleLine, unwrap } from "@/lib/api/client";
import type { Me } from "@/lib/api/types";
import { formatDate, useT } from "@/lib/i18n";
import { useAsync, useRefreshKeys } from "@/lib/hooks";
import { configStore, dataStore, nav, prefsStore, sessionStore, toast } from "@/lib/state";
import { useStore } from "@/lib/store";

import { BackButton, ErrorLine, Skeleton, Title } from "../ui";

// What PUT /me/avatar accepts. The size limit is server configuration (GET /app/config).
const AVATAR_TYPES = ["image/jpeg", "image/png"];
const avatarMaxBytes = () => configStore.get()?.limits.avatar_max_bytes ?? 5 * 1024 * 1024;

function Avatar({ me, size = 60 }: { me: Me | null; size?: number }) {
  return (
    <div className="avatar" style={{ width: size, height: size }}>
      {/* A plain <img>: avatars live on the object store, outside Next's image pipeline. */}
      {me?.user.avatar_url ? <img src={me.user.avatar_url} alt="" /> : "🧑‍🌾"}
    </div>
  );
}

export function Profile() {
  const t = useT();
  const prefs = useStore(prefsStore);
  const session = useStore(sessionStore);
  const data = useStore(dataStore);
  const me = data.me;

  if (!session) {
    return (
      <div className="nav-screen">
        <Title>{t("pf_title")}</Title>
        <div className="card" style={{ textAlign: "center" }}>
          <div className="avatar" style={{ margin: "0 auto 10px" }}>
            🧑‍🌾
          </div>
          <p className="muted" style={{ marginBottom: 12 }}>
            {t("app_me_signin_hint")}
          </p>
          <button className="btn" onClick={() => nav.go("signin")}>
            {t("app_signin")}
          </button>
        </div>
        <div className="menu" onClick={() => nav.drawer(true)}>
          <span className="mi">⚙️</span>
          <span>{t("dw_title")}</span>
          <span className="ar">›</span>
        </div>
      </div>
    );
  }

  const bound = data.home?.binding_state === "bound";
  const quota = me?.diagnosis_quota;
  return (
    <div className="nav-screen">
      <Title>{t("pf_title")}</Title>
      {!me ? (
        <Skeleton />
      ) : (
        <>
          <div className="card row" style={{ cursor: "pointer" }} onClick={() => nav.go("edit_profile")}>
            <Avatar me={me} />
            <div style={{ flex: 1, marginLeft: 4, minWidth: 0 }}>
              <div style={{ fontWeight: 700 }}>{me.user.nickname ?? t("pf_name")}</div>
              <div className="muted" style={{ fontSize: 12, overflow: "hidden", textOverflow: "ellipsis" }}>
                {me.user.email ?? me.user.phone}
              </div>
              <div className="muted" style={{ fontSize: 12 }}>
                {me.membership.is_vip ? t("app_plan_vip") : t("app_plan_free")}
                {me.membership.is_vip && me.membership.vip_until ? ` · ${t("app_vip_until", { date: formatDate(me.membership.vip_until, prefs.lang) })}` : ""}
              </div>
            </div>
            {!me.membership.is_vip ? (
              <span
                className="badge link"
                onClick={(e) => {
                  e.stopPropagation();
                  toast(t("app_vip_soon"));
                }}
              >
                {t("pf_up")}
              </span>
            ) : null}
          </div>

          <div className="grid2" style={{ marginBottom: 14 }}>
            <div className="card" style={{ textAlign: "center", margin: 0, cursor: "pointer" }} onClick={() => nav.go("points")}>
              <div style={{ fontSize: 20, fontWeight: 800, color: "var(--gold)" }}>{me.points_balance}</div>
              <div className="muted">{t("stat_pts_l")}</div>
            </div>
            <div className="card" style={{ textAlign: "center", margin: 0, cursor: "pointer" }} onClick={() => (bound ? nav.go("diagnosis") : toast(t("app_device_none")))}>
              <div style={{ fontSize: 20, fontWeight: 800, color: "var(--accent)" }}>{quota?.unlimited ? "∞" : quota?.remaining}</div>
              <div className="muted">{t("app_dx_left_l")}</div>
            </div>
          </div>
        </>
      )}

      <div className="menu" onClick={() => nav.go(bound ? "device" : "scan")}>
        <span className="mi">🪴</span>
        <span>{bound ? t("m_device") : t("m_bind")}</span>
        <span className="ar">›</span>
      </div>
      {bound ? (
        <>
          <div className="menu" onClick={() => nav.go("plant")}>
            <span className="mi">🌿</span>
            <span>{t("app_plant_edit")}</span>
            <span className="ar">›</span>
          </div>
          <div className="menu" onClick={() => nav.go("history")}>
            <span className="mi">📈</span>
            <span>{t("app_history_l")}</span>
            <span className="ar">›</span>
          </div>
          <div className="menu" onClick={() => nav.go("diagnosis")}>
            <span className="mi">🗂️</span>
            <span>{t("dh_link")}</span>
            <span className="ar">›</span>
          </div>
        </>
      ) : null}
      <div className="menu" onClick={() => nav.go("points")}>
        <span className="mi">🌟</span>
        <span>{t("stat_pts_l")}</span>
        <span className="ar">›</span>
      </div>
      <div className="menu" onClick={() => nav.tab("shop")}>
        <span className="mi">🛒</span>
        <span>{t("m_mall")}</span>
        <span className="ar">›</span>
      </div>
      <div className="menu" onClick={() => nav.drawer(true)}>
        <span className="mi">⚙️</span>
        <span>{t("dw_title")}</span>
        <span className="ar">›</span>
      </div>
    </div>
  );
}

export function EditProfile() {
  const t = useT();
  const data = useStore(dataStore);
  const me = data.me;
  const [nickname, setNickname] = useState(me?.user.nickname ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const file = useRef<HTMLInputElement>(null);

  useEffect(() => {
    setNickname(me?.user.nickname ?? "");
  }, [me?.user.nickname]);

  async function save() {
    setBusy(true);
    setError(null);
    try {
      // An empty nickname clears it (see PATCH /me in the contract).
      const updated = await unwrap(api.PATCH("/me", { body: { nickname: singleLine(nickname) } }));
      dataStore.set((d) => ({ ...d, me: updated }));
      toast(t("t_saved"));
      nav.back();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  // The picture is sent as the raw request body with its own content type; the server
  // re-encodes it (and so strips location and camera metadata).
  async function uploadAvatar(picked: File) {
    setError(null);
    // Checked here as well as on the server (413 payload_too_large above 5 MB; other
    // types are refused too): there is no point in sending megabytes to have them refused.
    if (picked.size > avatarMaxBytes() || !AVATAR_TYPES.includes(picked.type)) {
      setError(new Error(t("app_avatar_hint")));
      if (file.current) file.current.value = "";
      return;
    }
    setBusy(true);
    try {
      // A large body is a bad place to learn that the access token has expired: the server
      // answers 401 before reading it and the upload was for nothing. One small signed-in
      // call first renews the session if that is needed.
      await refreshMe();
      const updated = await rawCall<Me>("PUT", "/me/avatar", { body: picked, headers: { "Content-Type": picked.type } });
      dataStore.set((d) => ({ ...d, me: updated }));
      toast(t("t_saved"));
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
      if (file.current) file.current.value = "";
    }
  }

  async function removeAvatar() {
    setBusy(true);
    try {
      const updated = await unwrap(api.DELETE("/me/avatar"));
      dataStore.set((d) => ({ ...d, me: updated }));
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("ep_title")}</Title>
      <div className="card" style={{ textAlign: "center" }}>
        <div style={{ display: "flex", justifyContent: "center", cursor: "pointer" }} onClick={() => file.current?.click()}>
          <Avatar me={me} size={84} />
        </div>
        <div className="muted" style={{ marginTop: 8, cursor: "pointer" }} onClick={() => file.current?.click()}>
          {t("ep_av")}
        </div>
        <div className="muted" style={{ fontSize: 11 }}>
          {t("app_avatar_hint")}
        </div>
        {me?.user.avatar_url ? (
          <div className="demo-link">
            <span onClick={() => void removeAvatar()}>{t("app_avatar_remove")}</span>
          </div>
        ) : null}
        <input
          ref={file}
          type="file"
          accept="image/jpeg,image/png"
          style={{ display: "none" }}
          onChange={(e) => {
            const picked = e.target.files?.[0];
            if (picked) void uploadAvatar(picked);
          }}
        />
      </div>
      <div className="field">
        <label htmlFor="ep-nick">{t("ep_nick")}</label>
        <input id="ep-nick" maxLength={30} value={nickname} onChange={(e) => setNickname(e.target.value)} placeholder={t("pf_name")} />
      </div>
      <div className="field">
        <label>{t("ep_acct")}</label>
        <input value={me?.user.email ?? me?.user.phone ?? ""} readOnly />
      </div>
      <ErrorLine error={error} />
      <button className="btn" disabled={busy} onClick={() => void save()}>
        {t("g_save")}
      </button>
    </div>
  );
}

export function Points() {
  const t = useT();
  const prefs = useStore(prefsStore);
  const keys = useRefreshKeys();
  const page = useAsync(() => unwrap(api.GET("/points", { params: { query: { limit: 30 } } })), keys);

  return (
    <div className="nav-screen">
      <BackButton />
      <Title>{t("pt_title")}</Title>
      <ErrorLine error={page.error} />
      {!page.data ? (
        page.error ? null : (
          <Skeleton />
        )
      ) : (
        <>
          <div className="card" style={{ textAlign: "center" }}>
            <div className="big-pt">{page.data.balance}</div>
            <div className="muted">{t("pt_bal_l")}</div>
          </div>
          <div className="card">
            <b>{t("pt_rules_t")}</b>
            <p className="muted" style={{ marginTop: 6 }}>
              {t("app_points_rules")}
            </p>
          </div>
          <div className="card">
            <b>{t("pt_h")}</b>
            {page.data.items.length === 0 ? (
              <p className="muted" style={{ marginTop: 6 }}>
                {t("app_points_none")}
              </p>
            ) : null}
            {page.data.items.map((entry) => (
              <div className="kv" key={entry.id}>
                <span className="k">{formatDate(entry.created_at, prefs.lang)}</span>
                <span style={{ color: entry.amount >= 0 ? "var(--accent)" : "var(--red)", fontWeight: 700 }}>
                  {entry.amount >= 0 ? "+" : "−"}
                  {Math.abs(entry.amount)}
                </span>
                <span className="v">
                  {entry.title}
                  {entry.expires_at ? (
                    <span className="muted" style={{ display: "block", fontSize: 11 }}>
                      {t("app_points_expire", { date: formatDate(entry.expires_at, prefs.lang) })}
                    </span>
                  ) : null}
                </span>
              </div>
            ))}
          </div>
        </>
      )}
    </div>
  );
}

// Shown instead of every tab while the account is waiting to be deleted (PRD FR-12:
// seven days in which the request can be withdrawn). The server allows nothing else in
// this state.
export function PendingDeletion({ me }: { me: Me }) {
  const t = useT();
  const prefs = useStore(prefsStore);
  const [busy, setBusy] = useState(false);

  async function withdraw() {
    setBusy(true);
    try {
      const updated = await unwrap(api.DELETE("/me/deletion"));
      dataStore.set((d) => ({ ...d, me: updated }));
      await syncData();
      toast(t("app_deletion_withdrawn"));
    } catch (err) {
      toast(errorText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="nav-screen full">
      <div className="ok-hero">
        <div className="ok-ring" style={{ background: "linear-gradient(135deg,#f3b0b0,#e05252)" }}>
          🚫
        </div>
        <Title center>{t("dw_del")}</Title>
        <p style={{ fontWeight: 600 }}>{t("app_delete_pending", { date: formatDate(me.user.deletion?.purge_after, prefs.lang) })}</p>
        <p className="muted" style={{ marginTop: 8 }}>
          {me.user.email ?? me.user.phone}
        </p>
      </div>
      <button className="btn" disabled={busy} onClick={() => void withdraw()}>
        {t("app_delete_withdraw")}
      </button>
      <button className="btn ghost" disabled={busy} onClick={() => nav.drawer(true)}>
        {t("dw_title")}
      </button>
    </div>
  );
}
