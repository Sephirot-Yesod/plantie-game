package testkit

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
)

// NewDevice registers a virtual monitor, as the factory registry (or the developer
// tools) would, and returns it with its claim code and upload key.
func (a *App) NewDevice() *device.Registered {
	a.T.Helper()
	reg, err := a.Server.Devices.Register(context.Background(), "Monitor Pro", true)
	if err != nil {
		a.T.Fatalf("register device: %v", err)
	}
	return reg
}

// Bind binds a device to the client's account.
func (c *Client) Bind(dev *device.Registered) apigen.BindResult {
	c.app.T.Helper()
	var res apigen.BindResult
	c.TryBind(dev.Device.Serial, dev.ClaimCode).OK(200).Into(&res)
	return res
}

// TryBind sends a bind request and returns the raw response.
func (c *Client) TryBind(serial, claimCode string) *Response {
	c.app.T.Helper()
	return c.Do(http.MethodPost, "/devices", map[string]any{"serial": serial, "claim_code": claimCode})
}

// R builds one reading for an upload.
func R(at time.Time, temperature, humidity, soil float64) map[string]any {
	return map[string]any{
		"measured_at":       at.UTC().Format(time.RFC3339),
		"temperature_c":     temperature,
		"humidity_pct":      humidity,
		"soil_moisture_pct": soil,
	}
}

// Upload sends readings for one of the client's devices through the app path.
func (c *Client) Upload(deviceID uuid.UUID, readings ...map[string]any) apigen.ReadingsUploadResult {
	c.app.T.Helper()
	var res apigen.ReadingsUploadResult
	c.Do(http.MethodPost, "/devices/"+deviceID.String()+"/readings", map[string]any{
		"readings": readings,
		"device":   map[string]any{"battery_pct": 86, "rssi_dbm": -58, "firmware_version": "2.1.4", "report_interval_min": 10},
	}).OK(200).Into(&res)
	return res
}

// Refresh exchanges the refresh token for new tokens, as the app does when the access
// token has expired. Tests call it after moving the clock by more than half an hour.
func (c *Client) Refresh() {
	c.app.T.Helper()
	var tokens apigen.Tokens
	c.Do(http.MethodPost, "/auth/refresh", map[string]any{"refresh_token": c.RefreshToken}).OK(200).Into(&tokens)
	c.Token, c.RefreshToken = tokens.AccessToken, tokens.RefreshToken
}

// Home fetches the home screen.
func (c *Client) Home() apigen.Home {
	c.app.T.Helper()
	var home apigen.Home
	c.Do(http.MethodGet, "/home", nil).OK(200).Into(&home)
	return home
}

// Me fetches the account.
func (c *Client) Me() apigen.Me {
	c.app.T.Helper()
	var me apigen.Me
	c.Do(http.MethodGet, "/me", nil).OK(200).Into(&me)
	return me
}

// Owner signs in a new user, binds a new device and uploads one healthy reading taken
// "now". It is the starting point of most tests.
func (a *App) Owner() (*Client, apigen.BindResult, *device.Registered) {
	a.T.Helper()
	c := a.Client()
	c.SignIn("")
	dev := a.NewDevice()
	bind := c.Bind(dev)
	c.Upload(bind.Device.Id, R(a.Clock.Now(), 23, 55, 45))
	return c, bind, dev
}

// Backdate moves the start of a device's binding back, as the developer tool does, so a
// test can upload readings "from the past".
func (a *App) Backdate(deviceID uuid.UUID, d time.Duration) {
	a.T.Helper()
	if _, err := a.DB.Pool.Exec(context.Background(),
		`UPDATE device_bindings SET bound_at = $2 WHERE device_id = $1 AND unbound_at IS NULL`,
		deviceID, a.Clock.Now().Add(-d)); err != nil {
		a.T.Fatalf("backdate binding: %v", err)
	}
}

// GrantVIP makes a user a member for the given number of days (stands in for a purchase).
func (a *App) GrantVIP(userID uuid.UUID, days int) {
	a.T.Helper()
	now := a.Clock.Now()
	ends := now.AddDate(0, 0, days)
	if _, err := a.DB.Pool.Exec(context.Background(), `
		INSERT INTO entitlements (id, user_id, kind, source, source_ref, starts_at, ends_at, created_at, updated_at)
		VALUES ($1, $2, 'vip', 'dev', $3, $4, $5, $4, $4)
		ON CONFLICT (source, source_ref) DO UPDATE SET starts_at = EXCLUDED.starts_at, ends_at = EXCLUDED.ends_at, revoked_at = NULL`,
		uuid.New(), userID, "dev:"+userID.String(), now, ends); err != nil {
		a.T.Fatalf("grant VIP: %v", err)
	}
}

// Count runs a `SELECT count(*)` style query and returns the number.
func (a *App) Count(query string, args ...any) int {
	a.T.Helper()
	var n int
	if err := a.DB.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		a.T.Fatalf("count %q: %v", query, err)
	}
	return n
}
