package httpx

import (
	"context"
	"sync"

	"github.com/google/uuid"
)

// Principal is the signed-in user of the current request.
type Principal struct {
	UserID          uuid.UUID
	SessionID       uuid.UUID
	Role            string
	Status          string // active | pending_deletion
	Language        string
	Timezone        string
	TemperatureUnit string
}

// DevicePrincipal is a monitor that authenticated with its own key (direct upload).
type DevicePrincipal struct {
	DeviceID uuid.UUID
	Serial   string
}

// LocaleResolver picks the response language. Inputs may be empty.
type LocaleResolver func(queryLang, acceptLanguage, accountLanguage string) string

// RequestInfo carries what is known about the current request. It is created by the
// Info middleware, completed by authentication, and read by handlers and the error writer.
type RequestInfo struct {
	RequestID      string
	ClientIP       string
	InstallationID *uuid.UUID // from X-Installation-Id, when present and well-formed
	QueryLang      string
	AcceptLanguage string

	resolve LocaleResolver

	mu        sync.Mutex
	principal *Principal
	device    *DevicePrincipal
	operation string
}

type infoKey struct{}

// WithInfo attaches info to the context.
func WithInfo(ctx context.Context, info *RequestInfo) context.Context {
	return context.WithValue(ctx, infoKey{}, info)
}

// Info returns the request information. It never returns nil: outside a request (tests,
// background jobs) it returns an empty value whose locale is English.
func Info(ctx context.Context) *RequestInfo {
	if info, ok := ctx.Value(infoKey{}).(*RequestInfo); ok && info != nil {
		return info
	}
	return &RequestInfo{}
}

// SetPrincipal records the authenticated user.
func (i *RequestInfo) SetPrincipal(p *Principal) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.principal = p
}

// Principal returns the authenticated user, or nil.
func (i *RequestInfo) Principal() *Principal {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.principal
}

// SetDevice records the authenticated device.
func (i *RequestInfo) SetDevice(d *DevicePrincipal) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.device = d
}

// Device returns the authenticated device, or nil.
func (i *RequestInfo) Device() *DevicePrincipal {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.device
}

// SetOperation records the matched operation id for the access log.
func (i *RequestInfo) SetOperation(op string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.operation = op
}

// Operation returns the matched operation id, or "".
func (i *RequestInfo) Operation() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.operation
}

// Locale returns the language for this response: ?lang, then Accept-Language, then the
// account language, then the default. A per-request signal wins over the stored preference
// so that switching language in the app applies to the very next call.
func (i *RequestInfo) Locale() string {
	account := ""
	if p := i.Principal(); p != nil {
		account = p.Language
	}
	if i.resolve == nil {
		if account != "" {
			return account
		}
		return "en"
	}
	return i.resolve(i.QueryLang, i.AcceptLanguage, account)
}

// User returns the signed-in user of the request. Handlers of operations that declare
// bearer security can rely on it: the request would not have reached them otherwise.
func User(ctx context.Context) *Principal {
	if p := Info(ctx).Principal(); p != nil {
		return p
	}
	// Reaching this means an operation without `security` asked for the user: a bug.
	panic("httpx.User called on a request without an authenticated user")
}

// Locale is shorthand for Info(ctx).Locale().
func Locale(ctx context.Context) string { return Info(ctx).Locale() }
