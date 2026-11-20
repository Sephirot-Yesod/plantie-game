package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/apigen"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/iotsim"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/blob"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/scheduler"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
)

// Start is where the fake clock begins: a Friday morning, mid-month, no DST change nearby.
var Start = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

// App is the whole server wired for a test.
type App struct {
	T      testing.TB
	Server *server.App
	Cfg    *config.Config
	DB     *pg.DB
	Clock  *clock.Fake
	// Outbox holds the sign-in codes that would have been sent.
	Outbox *notify.Recorder
	// Blobs holds uploaded profile pictures.
	Blobs *blob.Memory
	// Cloud stands in for AWS IoT's data endpoint: what the server sends to monitors ends
	// up here, and a test plays the monitor.
	Cloud *iotsim.Cloud
	// Runner runs background sweeps on demand.
	Runner  *scheduler.Runner
	Catalog *i18n.Catalog
	URL     string

	contract *Contract
}

// Option adjusts the test configuration.
type Option func(*options)

type options struct {
	cfg      func(*config.Config)
	notifier notify.Notifier
}

// WithConfig changes the configuration before the server is built.
func WithConfig(fn func(*config.Config)) Option { return func(o *options) { o.cfg = fn } }

// WithNotifier replaces the delivery driver behind the outbox (for failure tests).
func WithNotifier(n notify.Notifier) Option { return func(o *options) { o.notifier = n } }

// Config returns the configuration tests run with: production-like rules, test secrets.
func Config() *config.Config {
	return &config.Config{
		Environment:           config.EnvTest,
		HTTPAddr:              ":0",
		DatabaseURL:           "postgres://unused",
		JWTSecretKey:          []byte("test-jwt-secret-key-0123456789abcdef"),
		AppSecret:             []byte("test-app-secret-0123456789abcdefghij"),
		AccessTokenTTL:        30 * time.Minute,
		RefreshIdleTTL:        90 * 24 * time.Hour,
		RefreshAbsoluteTTL:    365 * 24 * time.Hour,
		RefreshReuseGrace:     60 * time.Second,
		OTPTTL:                10 * time.Minute,
		OTPResendAfter:        60 * time.Second,
		OTPMaxAttempts:        5,
		OTPLockDuration:       15 * time.Minute,
		OTPMaxSendsPerDay:     10,
		AuthEmailEnabled:      true,
		MailDriver:            "log",
		SMTPTLS:               "none",
		SMSDriver:             "log",
		FreeDiagnosesPerMonth: 5,
		MaxDevicesPerAccount:  1,
		DeviceOfflineAfter:    2 * time.Hour,
		DeviceBindProof:       config.BindProofClaimCode, // tests of binding by id alone opt in with WithConfig
		DeviceBindSeenWithin:  2 * time.Hour,
		DevicePrebindGrace:    10 * time.Minute,
		IoTTopicPrefix:        "plantie-test",
		IoTMaxAge:             72 * time.Hour,
		IoTBackfillMaxAge:     7 * 24 * time.Hour,
		IoTBatchMaxRecords:    24,
		// Everything the server sends to monitors is switched on; it goes to App.Cloud.
		IoTLink:                     config.IoTLinkAWS,
		AWSRegion:                   "eu-central-1",
		IoTDataEndpoint:             "test-ats.iot.eu-central-1.amazonaws.com", // never called
		DisplayPublisherEnabled:     true,
		DisplayPoll:                 time.Second,
		DisplayRetry:                60 * time.Second,
		DisplayMaxAttempts:          3,
		DisplayAckTimeout:           60 * time.Second,
		DisplayShadowEnabled:        true,
		DisplayShadowScope:          config.ShadowScopeEnvironment,
		DisplayShadowPoll:           2 * time.Second,
		DisplayShadowConfirm:        30 * time.Second,
		DisplayShadowConfirmTimeout: 24 * time.Hour,
		IngestMaxBatch:              500,
		IngestMaxAge:                30 * 24 * time.Hour,
		IngestFutureTolerance:       5 * time.Minute,
		UnbindRetentionDays:         30,
		AccountDeletionGraceDays:    7,
		MediaPublicBaseURL:          "https://media.example.test",
		LegalTermsURL:               "https://example.test/terms",
		LegalPrivacyURL:             "https://example.test/privacy",
		SupportURL:                  "https://example.test/support",
		MinAppVersion:               "1.0.0",
	}
}

// NewApp starts the server against a fresh database. Tests that need a database are
// skipped when TEST_DATABASE_URL is not set.
func NewApp(t testing.TB, opts ...Option) *App {
	t.Helper()
	o := &options{}
	for _, opt := range opts {
		opt(o)
	}
	cfg := Config()
	if o.cfg != nil {
		o.cfg(cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("test configuration is not valid: %v", err)
	}

	database := DB(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		logger = slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}
	catalog, err := i18n.NewCatalog(ctx, database, logger)
	if err != nil {
		t.Fatalf("load translations: %v", err)
	}
	clk := clock.NewFake(Start)
	outbox := &notify.Recorder{Next: o.notifier}

	blobs, cloud := blob.NewMemory(), iotsim.New()
	srv, err := server.New(server.Deps{
		Cfg: cfg, Log: logger, DB: database, Clock: clk, Catalog: catalog, Notifier: outbox, Blobs: blobs, IoTLink: cloud,
		Version: "test",
	})
	if err != nil {
		t.Fatalf("build server: %v", err)
	}
	runner := scheduler.New(database, clk, logger)
	for _, sweep := range srv.Sweeps() {
		runner.Register(sweep)
	}

	ts := httptest.NewServer(srv.Handler)
	t.Cleanup(ts.Close)

	contract, err := NewContract()
	if err != nil {
		t.Fatalf("load OpenAPI document: %v", err)
	}

	return &App{
		T: t, Server: srv, Cfg: cfg, DB: database, Clock: clk, Outbox: outbox, Blobs: blobs, Cloud: cloud, Runner: runner,
		Catalog: catalog, URL: ts.URL, contract: contract,
	}
}

type testWriter struct{ t testing.TB }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

// Sweep runs one background sweep now.
func (a *App) Sweep(name string) string {
	a.T.Helper()
	summary, err := a.Runner.RunOnce(context.Background(), name)
	if err != nil {
		a.T.Fatalf("sweep %s: %v", name, err)
	}
	return summary
}

// Client is an API caller with its own identity (token, language, install id).
type Client struct {
	app            *App
	Token          string
	RefreshToken   string
	Lang           string
	InstallationID string
	UserID         uuid.UUID
	Email          string
	// Header is added to every request.
	Header http.Header
	// NoAutoRefresh makes an expired access token visible to the test. By default the
	// client does what the app does: refresh once and repeat the call.
	NoAutoRefresh bool
}

// Client returns an anonymous client with a new installation id.
func (a *App) Client() *Client {
	return &Client{app: a, Lang: "en", InstallationID: uuid.NewString(), Header: http.Header{}}
}

// Response is a decoded-on-demand HTTP response.
type Response struct {
	t      testing.TB
	Status int
	Header http.Header
	Body   []byte
	method string
	path   string
}

// Do sends a request to the API (path is relative to /api/v1) and validates the response
// against the OpenAPI document: status, headers and body schema must all be documented.
func (c *Client) Do(method, path string, body any) *Response {
	c.app.T.Helper()
	res := c.do(method, server.APIPrefix+path, body, true)
	if res.Status == http.StatusUnauthorized && res.Code() == "token_expired" && !c.NoAutoRefresh && c.RefreshToken != "" {
		refreshed := c.do(http.MethodPost, server.APIPrefix+"/auth/refresh", map[string]any{"refresh_token": c.RefreshToken}, true)
		if refreshed.Status == http.StatusOK {
			var tokens apigen.Tokens
			refreshed.Into(&tokens)
			c.Token, c.RefreshToken = tokens.AccessToken, tokens.RefreshToken
			res = c.do(method, server.APIPrefix+path, body, true)
		}
	}
	return res
}

// Raw sends a request to an absolute path without contract validation (health checks,
// paths that are not in the contract).
func (c *Client) Raw(method, path string, body any) *Response {
	c.app.T.Helper()
	return c.do(method, path, body, false)
}

func (c *Client) do(method, fullPath string, body any, validate bool) *Response {
	t := c.app.T
	t.Helper()
	out, req, err := c.send(method, fullPath, body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, fullPath, err)
	}
	if validate {
		c.app.validate(req, out)
	}
	return out
}

// Try sends a request to the API without failing the test and without contract
// validation. It is safe to call from several goroutines at once, which is what the
// concurrency tests need; they inspect the collected responses afterwards.
func (c *Client) Try(method, path string, body any) (*Response, error) {
	out, _, err := c.send(method, server.APIPrefix+path, body)
	return out, err
}

func (c *Client) send(method, fullPath string, body any) (*Response, *http.Request, error) {
	var reader io.Reader
	contentType := ""
	switch b := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(b)
	case string:
		reader, contentType = strings.NewReader(b), "application/json"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return nil, nil, fmt.Errorf("encode request body: %w", err)
		}
		reader, contentType = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequest(method, c.app.URL+fullPath, reader)
	if err != nil {
		return nil, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Lang != "" {
		req.Header.Set("Accept-Language", c.Lang)
	}
	if c.InstallationID != "" {
		req.Header.Set("X-Installation-Id", c.InstallationID)
	}
	for k, vs := range c.Header {
		for _, v := range vs {
			req.Header.Set(k, v)
		}
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read body: %w", err)
	}
	return &Response{t: c.app.T, Status: res.StatusCode, Header: res.Header, Body: raw, method: method, path: fullPath}, req, nil
}

// Parallel runs fn n times at once and returns the results in call order.
func Parallel[T any](n int, fn func(i int) T) []T {
	out := make([]T, n)
	start := make(chan struct{})
	done := make(chan struct{})
	for i := 0; i < n; i++ {
		go func(i int) {
			<-start
			out[i] = fn(i)
			done <- struct{}{}
		}(i)
	}
	close(start)
	for i := 0; i < n; i++ {
		<-done
	}
	return out
}

// Code returns the error code of a response, or "" for a success or an unreadable body.
func (r *Response) Code() string {
	if r == nil || r.Status < 400 {
		return ""
	}
	var env apigen.Error
	if json.Unmarshal(r.Body, &env) != nil {
		return ""
	}
	return env.Code
}

// validate checks a response against the contract.
func (a *App) validate(req *http.Request, res *Response) {
	a.T.Helper()
	if err := a.contract.Check(req, res.Status, res.Header, res.Body); err != nil {
		a.T.Fatalf("%s %s (status %d): %v\nbody: %s", res.method, res.path, res.Status, err, excerpt(res.Body))
	}
}

// excerpt shortens a body for failure messages.
func excerpt(body []byte) string {
	const max = 600
	if len(body) <= max {
		return string(body)
	}
	return string(body[:max]) + fmt.Sprintf("… (%d bytes)", len(body))
}

// OK fails the test unless the status is the expected one, and returns the response.
func (r *Response) OK(status int) *Response {
	r.t.Helper()
	if r.Status != status {
		r.t.Fatalf("%s %s: status %d, want %d\nbody: %s", r.method, r.path, r.Status, status, excerpt(r.Body))
	}
	return r
}

// Into decodes the JSON body.
func (r *Response) Into(v any) *Response {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		r.t.Fatalf("%s %s: decode body: %v\nbody: %s", r.method, r.path, err, excerpt(r.Body))
	}
	return r
}

// Error decodes the error envelope.
func (r *Response) Error() apigen.Error {
	r.t.Helper()
	var env apigen.Error
	r.Into(&env)
	return env
}

// Fails asserts an error response with the given status and code and returns its envelope.
func (r *Response) Fails(status int, code string) apigen.Error {
	r.t.Helper()
	if r.Status != status {
		r.t.Fatalf("%s %s: status %d, want %d (%s)\nbody: %s", r.method, r.path, r.Status, status, code, excerpt(r.Body))
	}
	env := r.Error()
	if env.Code != code {
		r.t.Fatalf("%s %s: error code %q, want %q\nbody: %s", r.method, r.path, env.Code, code, excerpt(r.Body))
	}
	return env
}

// Param returns one parameter of an error envelope.
func Param(env apigen.Error, name string) any {
	if env.Params == nil {
		return nil
	}
	return (*env.Params)[name]
}

// SignIn signs the client in with a fresh e-mail address (or the one given) and returns
// whether the account was new.
func (c *Client) SignIn(email string) bool {
	t := c.app.T
	t.Helper()
	if email == "" {
		email = fmt.Sprintf("user-%s@example.test", uuid.NewString()[:8])
	}
	var challenge apigen.CodeChallenge
	c.Do(http.MethodPost, "/auth/code", map[string]any{"channel": "email", "identifier": email}).OK(200).Into(&challenge)
	code := c.app.CodeFor(email)
	var session apigen.Session
	c.Do(http.MethodPost, "/auth/verify", map[string]any{"challenge_id": challenge.ChallengeId, "code": code}).OK(200).Into(&session)
	c.Token, c.RefreshToken = session.Tokens.AccessToken, session.Tokens.RefreshToken
	c.UserID, c.Email = session.User.Id, email
	return session.IsNewUser
}

// CodeFor returns the latest sign-in code "sent" to an address.
func (a *App) CodeFor(to string) string {
	a.T.Helper()
	m, ok := a.Outbox.Last(strings.ToLower(to))
	if !ok {
		a.T.Fatalf("no message was sent to %s", to)
	}
	return m.Code
}

// WrongCode returns a six-digit code that is certainly not the right one.
func WrongCode(right string) string {
	if right == "000000" {
		return "000001"
	}
	return "000000"
}
