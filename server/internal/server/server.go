// Package server wires the HTTP API: middleware, request validation against the OpenAPI
// contract, authentication, and the per-domain handlers.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/account"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/appconfig"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/auth"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/condition"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/device"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/diagnosis"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/display"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/home"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/iotingest"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/plant"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/blob"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/ratelimit"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/points"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/telemetry"
)

// APIPrefix is the versioned base path of the public API.
const APIPrefix = "/api/v1"

const (
	defaultBodyLimit = 1 << 20 // 1 MiB: the largest JSON body is a 500-reading batch (~60 kB)
	avatarBodyLimit  = 6 << 20 // 5 MB images plus headroom
)

// Deps is everything the HTTP layer needs from the outside.
type Deps struct {
	Cfg     *config.Config
	Log     *slog.Logger
	DB      *pg.DB
	Clock   clock.Clock
	Catalog *i18n.Catalog
	// Notifier delivers sign-in codes.
	Notifier notify.Notifier
	// Blobs stores profile pictures; nil when object storage is not configured.
	Blobs blob.Store
	// IoTLink reaches the monitors (AWS IoT's data endpoint); nil when nothing is sent to
	// them from this process.
	IoTLink display.Link
	Version string
}

// Handlers of the individual domains. The aliases give each embedded handler a distinct
// field name; together their methods implement apigen.StrictServerInterface.
type (
	configAPI    = appconfig.Handler
	i18nAPI      = i18n.Handler
	authAPI      = auth.Handler
	accountAPI   = account.Handler
	pointsAPI    = points.Handler
	deviceAPI    = device.Handler
	plantAPI     = plant.Handler
	telemetryAPI = telemetry.Handler
	homeAPI      = home.Handler
	diagnosisAPI = diagnosis.Handler
)

// API is the implementation of the generated server interface.
type API struct {
	*configAPI
	*i18nAPI
	*authAPI
	*accountAPI
	*pointsAPI
	*deviceAPI
	*plantAPI
	*telemetryAPI
	*homeAPI
	*diagnosisAPI
}

var _ apigen.StrictServerInterface = (*API)(nil)

// App is the assembled server.
type App struct {
	// Handler serves everything: the API, health checks and whatever is mounted on Mux.
	Handler http.Handler
	// Mux is the root router. Developer tools mount their routes here.
	Mux       *http.ServeMux
	Responder *httpx.Responder

	// Services, exposed for the scheduler, the developer tools and tests.
	Deps      Deps
	Auth      *auth.Service
	Account   *account.Service
	Devices   *device.Service
	Plants    *plant.Service
	Telemetry *telemetry.Service
	Diagnoses *diagnosis.Service
	// IoT takes in the messages the monitors send through AWS IoT (queue worker, and in
	// developer builds an endpoint that stands in for the queue).
	IoT *iotingest.Service
	// Display decides what the face on a monitor shows and gets it there.
	Display *display.Service

	authenticator *auth.Authenticator
}

// New builds the HTTP application.
func New(d Deps) (*App, error) {
	responder := &httpx.Responder{Log: d.Log, Translate: d.Catalog.Lookup}
	app := &App{Responder: responder, Deps: d}

	limiter := &ratelimit.Limiter{DB: d.DB, Clock: d.Clock}
	app.Plants = &plant.Service{DB: d.DB, Clock: d.Clock, Catalog: d.Catalog}
	app.Devices = &device.Service{DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Catalog: d.Catalog, Limiter: limiter, Log: d.Log}
	app.Telemetry = &telemetry.Service{DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Devices: app.Devices, Log: d.Log}
	evaluator := &condition.Evaluator{Plants: app.Plants, Telemetry: app.Telemetry, Devices: app.Devices}
	app.Display = &display.Service{DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Log: d.Log, Condition: evaluator}
	if d.IoTLink != nil { // as with Blobs: a nil interface is what "no link" must look like
		app.Display.Link = d.IoTLink
	}
	app.Devices.OnBindingChange = app.Display.BindingChanged
	app.IoT = &iotingest.Service{
		DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Devices: app.Devices, Telemetry: app.Telemetry, Display: app.Display, Log: d.Log,
	}
	app.Diagnoses = &diagnosis.Service{
		DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Catalog: d.Catalog,
		Plants: app.Plants, Devices: app.Devices, Telemetry: app.Telemetry, Log: d.Log,
	}
	app.Account = &account.Service{
		DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Catalog: d.Catalog, Log: d.Log, Unbinder: app.Devices,
	}
	if d.Blobs != nil { // a nil interface, not a typed nil, is what "no storage" must look like
		app.Account.Blobs = d.Blobs
	}
	app.Auth = &auth.Service{
		DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Catalog: d.Catalog, Notifier: d.Notifier, Limiter: limiter, Log: d.Log,
	}
	app.authenticator = &auth.Authenticator{Svc: app.Auth, Device: app.Devices.AuthenticateKey}
	app.registerPurgers()

	api := &API{
		configAPI:    &appconfig.Handler{Cfg: d.Cfg, Catalog: d.Catalog, Clock: d.Clock},
		i18nAPI:      &i18n.Handler{Catalog: d.Catalog},
		authAPI:      &auth.Handler{Svc: app.Auth, Account: app.Account},
		accountAPI:   &account.Handler{Svc: app.Account},
		pointsAPI:    &points.Handler{DB: d.DB, Catalog: d.Catalog},
		deviceAPI:    &device.Handler{Svc: app.Devices, Plants: app.Plants},
		plantAPI:     &plant.Handler{Svc: app.Plants},
		telemetryAPI: &telemetry.Handler{Svc: app.Telemetry, Plants: app.Plants},
		homeAPI: &home.Handler{
			DB: d.DB, Clock: d.Clock, Cfg: d.Cfg, Catalog: d.Catalog,
			Devices: app.Devices, Plants: app.Plants, Condition: evaluator, Diagnoses: app.Diagnoses,
		},
		diagnosisAPI: &diagnosis.Handler{Svc: app.Diagnoses},
	}

	// Every request is validated against the same document the clients are generated
	// from, before a handler sees it. The validator also decides 404/405 and calls the
	// authenticator for operations that declare `security`.
	spec, err := apigen.GetSpec()
	if err != nil {
		return nil, fmt.Errorf("load embedded OpenAPI document: %w", err)
	}
	validate, err := responder.Validator(spec, APIPrefix, app.authenticator.Authenticate)
	if err != nil {
		return nil, fmt.Errorf("build request validator: %w", err)
	}

	strict := apigen.NewStrictHandlerWithOptions(api, []apigen.StrictMiddlewareFunc{app.operationMiddleware},
		apigen.StrictHTTPServerOptions{
			RequestErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
				responder.Error(w, r, httpx.Err(http.StatusBadRequest, httpx.CodeMalformedRequest).Because(err))
			},
			ResponseErrorHandlerFunc: responder.Error,
		})
	apiMux := http.NewServeMux()
	apigen.HandlerWithOptions(strict, apigen.StdHTTPServerOptions{
		BaseURL:          APIPrefix,
		BaseRouter:       apiMux,
		ErrorHandlerFunc: app.parameterError,
	})

	root := http.NewServeMux()
	root.Handle(APIPrefix+"/", validate(apiMux))
	root.HandleFunc("GET /healthz", app.healthz)
	root.HandleFunc("GET /readyz", app.readyz)
	if d.Cfg.MediaServedByAPI {
		root.HandleFunc("GET /media/{key...}", app.media)
	}
	if !d.Cfg.IsProduction() {
		if err := app.mountOpenAPIDocument(root); err != nil {
			return nil, err
		}
	}
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		responder.Error(w, r, httpx.NotFound())
	})

	app.Mux = root
	app.Handler = httpx.Chain(root,
		httpx.WithRequestInfo(d.Cfg.TrustedProxyHops, d.Catalog.Resolve),
		responder.Observe("/healthz", "/readyz"),
		httpx.CORS(d.Cfg.CORSAllowedOrigins),
		httpx.LimitBody(bodyLimit),
	)
	return app, nil
}

func bodyLimit(r *http.Request) int64 {
	if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/me/avatar") {
		return avatarBodyLimit
	}
	return defaultBodyLimit
}

// Operations a signed-in account may still call while its deletion is pending.
var allowedWhilePendingDeletion = map[string]bool{
	"GetMe":            true,
	"WithdrawDeletion": true,
	"RequestDeletion":  true,
	"Logout":           true,
	// The app registers its install on every launch, whoever is signed in.
	"PutInstallation": true,
}

// Operations without `security` that link to the account when a valid token is present.
var optionalAuthentication = map[string]bool{
	"PutInstallation": true,
}

// operationMiddleware runs around every API handler, after validation and authentication.
func (a *App) operationMiddleware(next apigen.StrictHandlerFunc, operationID string) apigen.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		info := httpx.Info(ctx)
		info.SetOperation(operationID)

		if optionalAuthentication[operationID] && info.Principal() == nil {
			info.SetPrincipal(a.authenticator.Optional(ctx, r))
		}
		if p := info.Principal(); p != nil && p.Status == account.StatusPendingDeletion && !allowedWhilePendingDeletion[operationID] {
			return nil, httpx.Err(http.StatusForbidden, account.CodePendingDeletion)
		}
		return next(ctx, w, r, request)
	}
}

// parameterError reports a path, query or header parameter the generated code could not
// read. The validator catches nearly all of these first; this is the safety net.
func (a *App) parameterError(w http.ResponseWriter, r *http.Request, err error) {
	field := httpx.Field{In: "query", Message: "is not valid"}
	in := func(name string) string {
		if r.PathValue(name) != "" {
			return "path"
		}
		return "query"
	}
	var (
		badFormat  *apigen.InvalidParamFormatError
		missing    *apigen.RequiredParamError
		missingHdr *apigen.RequiredHeaderError
		tooMany    *apigen.TooManyValuesForParamError
		badJSON    *apigen.UnmarshalingParamError
	)
	switch {
	case errors.As(err, &badFormat):
		field.In, field.Field = in(badFormat.ParamName), badFormat.ParamName
	case errors.As(err, &missing):
		field.Field, field.Message = missing.ParamName, "is required"
	case errors.As(err, &missingHdr):
		field.In, field.Field, field.Message = "header", missingHdr.ParamName, "is required"
	case errors.As(err, &tooMany):
		field.Field, field.Message = tooMany.ParamName, "must be given once"
	case errors.As(err, &badJSON):
		field.Field = badJSON.ParamName
	}
	a.Responder.Error(w, r, httpx.Invalid(field).Because(err))
}

func (a *App) healthz(w http.ResponseWriter, _ *http.Request) {
	httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok", "version": a.Deps.Version})
}

// readyz reports whether the instance can serve traffic (database reachable), and which
// build it is. (The build is also in /healthz, but some hosts keep that path to themselves:
// on Cloud Run a request for /healthz never reaches the server.)
func (a *App) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.Deps.DB.Pool.Ping(ctx); err != nil {
		a.Deps.Log.Warn("readiness check failed", "err", err)
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]string{"status": "ready", "version": a.Deps.Version})
}

// mountOpenAPIDocument serves the contract itself outside production, for the simulator
// and for anyone exploring the API.
func (a *App) mountOpenAPIDocument(mux *http.ServeMux) error {
	spec, err := apigen.GetSpec() // a fresh copy: the validator modifies the one it is given
	if err != nil {
		return err
	}
	raw, err := spec.MarshalJSON()
	if err != nil {
		return err
	}
	mux.HandleFunc("GET "+APIPrefix+"/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	})
	return nil
}
