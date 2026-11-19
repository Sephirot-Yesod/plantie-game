package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
)

// Security scheme names in api/openapi.yaml.
const (
	SchemeBearer    = "bearerAuth"
	SchemeDeviceKey = "deviceKey"
)

// DeviceAuthenticator checks a monitor's own key for the direct-upload path.
// It returns nil when serial and key do not match a registered device.
type DeviceAuthenticator func(ctx context.Context, serial, key string) (*httpx.DevicePrincipal, error)

// Authenticator is called by the request validator for every operation that declares
// `security` in the OpenAPI document, before the request body is read. Operations without
// it never reach here, and handlers of operations with it can rely on httpx.User /
// RequestInfo.Device.
type Authenticator struct {
	Svc    *Service
	Device DeviceAuthenticator
}

// Authenticate implements httpx.AuthenticateFunc.
func (a *Authenticator) Authenticate(r *http.Request, scheme string, pathParams map[string]string) error {
	ctx := r.Context()
	info := httpx.Info(ctx)

	switch scheme {
	case SchemeBearer:
		principal, err := a.bearer(ctx, r)
		if err != nil {
			return err
		}
		info.SetPrincipal(principal)
		return nil

	case SchemeDeviceKey:
		key := r.Header.Get(httpx.HeaderDeviceKey)
		serial := pathParams["serial"]
		if key == "" || serial == "" || a.Device == nil {
			return httpx.Err(http.StatusUnauthorized, CodeDeviceKeyInvalid)
		}
		device, err := a.Device(ctx, serial, key)
		if err != nil {
			return httpx.Internal(err)
		}
		if device == nil {
			return httpx.Err(http.StatusUnauthorized, CodeDeviceKeyInvalid)
		}
		info.SetDevice(device)
		return nil
	}
	return httpx.Internal(errors.New("unknown security scheme " + scheme))
}

// bearer verifies the access token and then the session behind it. The database lookup on
// every request is what makes sign-out, account deletion and role changes immediate.
func (a *Authenticator) bearer(ctx context.Context, r *http.Request) (*httpx.Principal, error) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return nil, httpx.Unauthorized()
	}
	userID, sessionID, err := a.Svc.parseAccessToken(strings.TrimSpace(token))
	if errors.Is(err, errTokenExpired) {
		return nil, httpx.Err(http.StatusUnauthorized, httpx.CodeTokenExpired)
	}
	if err != nil {
		return nil, httpx.Unauthorized()
	}

	row, err := a.Svc.DB.Q().GetSessionPrincipal(ctx, sessionID)
	if pg.NoRows(err) {
		return nil, httpx.Err(http.StatusUnauthorized, CodeSessionRevoked)
	}
	if err != nil {
		return nil, httpx.Internal(err)
	}
	switch {
	case row.UserID != userID:
		return nil, httpx.Unauthorized()
	case row.RevokedAt != nil, row.Status == account.StatusDeleted:
		return nil, httpx.Err(http.StatusUnauthorized, CodeSessionRevoked)
	}
	return &httpx.Principal{
		UserID:          row.UserID,
		SessionID:       row.SessionID,
		Role:            row.Role,
		Status:          row.Status,
		Language:        row.Language,
		Timezone:        row.Timezone,
		TemperatureUnit: row.TemperatureUnit,
	}, nil
}

// Optional attaches the user when a request to an operation without `security` carries a
// valid bearer token (used by PUT /installations to link the install). Any failure simply
// means "anonymous".
func (a *Authenticator) Optional(ctx context.Context, r *http.Request) *httpx.Principal {
	if r.Header.Get("Authorization") == "" {
		return nil
	}
	principal, err := a.bearer(ctx, r)
	if err != nil {
		return nil
	}
	return principal
}
