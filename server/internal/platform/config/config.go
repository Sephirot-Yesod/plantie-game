// Package config loads the server's settings from the environment.
//
// Real environment variables always win. For local work a `.env` file in the
// working directory or its parent is loaded first-found, never overriding a
// variable that is already set (the same rule plantie-go uses).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// Environments the server accepts. Anything else is a start-up error, so a
// missing or misspelled value can never switch developer tools on by accident.
const (
	EnvLocal      = "local"
	EnvTest       = "test"
	EnvStaging    = "staging"
	EnvProduction = "production"
)

// topicPrefix is the first level of the MQTT topics the monitors publish on.
var topicPrefix = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Bind-proof modes. The monitors are the hardware of the older plantie system, which has no
// secret an app could read while pairing: a device is bound by its id, first come first
// served, as plantie does it (none). claim_code is for hardware that carries such a secret.
const (
	BindProofClaimCode = "claim_code"
	BindProofNone      = "none"
)

// Config is the full, validated configuration.
type Config struct {
	Environment        string
	HTTPAddr           string
	PublicBaseURL      string
	TrustedProxyHops   int
	CORSAllowedOrigins []string
	LogLevel           slog.Level

	DatabaseURL             string
	DBMaxConns              int32
	DBAllowedSchemaVersions []int64
	MigrateOnStart          bool

	JWTSecretKey []byte
	AppSecret    []byte

	AccessTokenTTL     time.Duration
	RefreshIdleTTL     time.Duration
	RefreshAbsoluteTTL time.Duration
	RefreshReuseGrace  time.Duration

	OTPTTL                 time.Duration
	OTPResendAfter         time.Duration
	OTPMaxAttempts         int
	OTPLockDuration        time.Duration
	OTPMaxSendsPerDay      int
	AuthEmailEnabled       bool
	AuthPhoneEnabled       bool
	SMSAllowedCountryCodes []string

	MailDriver   string
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	SMTPTLS      string
	MailFrom     string
	SMSDriver    string
	// MAIL_DRIVER=brevo sends through Brevo's API (the provider of the plantie system).
	// The sandbox makes Brevo check a request and drop the message. MailDailyLimit is a
	// ceiling on e-mails a day for an environment that shares its mail account; 0 is none.
	BrevoAPIKey    string
	BrevoAPIURL    string
	BrevoSandbox   bool
	MailDailyLimit int

	FreeDiagnosesPerMonth    int
	MaxDevicesPerAccount     int
	DeviceOfflineAfter       time.Duration
	DeviceBindProof          string
	DeviceBindSeenWithin     time.Duration
	DevicePrebindGrace       time.Duration
	IngestMaxBatch           int
	IngestMaxAge             time.Duration
	IngestFutureTolerance    time.Duration
	UnbindRetentionDays      int
	AccountDeletionGraceDays int
	SchedulerEnabled         bool

	LegalTermsURL   string
	LegalPrivacyURL string
	SupportURL      string
	MinAppVersion   string

	S3Endpoint         string
	S3UseSSL           bool
	S3Region           string
	S3Bucket           string
	S3AccessKeyID      string
	S3SecretAccessKey  string
	S3AutoCreateBucket bool
	MediaPublicBaseURL string
	// MediaServedByAPI makes the server hand out profile pictures itself, under /media,
	// for a deployment without a public bucket or a CDN in front of it.
	MediaServedByAPI bool

	// The monitors report through AWS IoT Core; an IoT rule copies each message to an SQS
	// queue, which this server reads (same settings as the plantie server).
	IoTWorkerEnabled   bool
	AWSRegion          string
	IoTQueueURL        string
	IoTTopicPrefix     string // messages arrive on <prefix>/data/<device id>
	IoTMaxAge          time.Duration
	IoTBackfillMaxAge  time.Duration
	IoTBatchMaxRecords int
	IoTSQSWaitTime     time.Duration
	IoTSQSVisibility   time.Duration
	IoTSQSMaxMessages  int
	IoTSQSErrorSleep   time.Duration

	// The other direction: what the server sends to a monitor, which is the face on its
	// screen (package display; same settings as the plantie server where it has them).
	// IoTLink says how monitors are reached: through AWS IoT's data endpoint, or through
	// the stand-in that the developer tools provide.
	IoTLink         string
	IoTDataEndpoint string // the account's "ats" data endpoint, a host name or an https URL
	// A monitor that is plugged in gets a message on <prefix>/display/<device id> and
	// acknowledges on <prefix>/display/ack/<device id>, which a second IoT rule copies to
	// its own queue.
	DisplayPublisherEnabled bool
	DisplayPoll             time.Duration
	DisplayRetry            time.Duration
	DisplayMaxAttempts      int
	DisplayAckTimeout       time.Duration
	DisplayAckWorkerEnabled bool
	DisplayAckQueueURL      string
	// A monitor on battery reads the named shadow <prefix>-display when it wakes up.
	// The scope is "allowlist" (only the listed device ids, for a careful start) or
	// "environment" (every monitor).
	DisplayShadowEnabled        bool
	DisplayShadowScope          string
	DisplayShadowDeviceIDs      []string
	DisplayShadowPoll           time.Duration
	DisplayShadowConfirm        time.Duration
	DisplayShadowConfirmTimeout time.Duration

	DevToolsEnabled bool
	DevToolsToken   string
}

// IsProduction reports whether this is the production environment.
func (c *Config) IsProduction() bool { return c.Environment == EnvProduction }

// StorageConfigured reports whether object storage settings are present.
func (c *Config) StorageConfigured() bool { return c.S3Endpoint != "" && c.S3Bucket != "" }

// Load reads `.env` files (if any) and the environment, and validates the result.
func Load() (*Config, error) {
	for _, f := range []string{".env", "../.env"} {
		if _, err := os.Stat(f); err == nil {
			if err := godotenv.Load(f); err != nil { // Load never overrides existing variables
				return nil, fmt.Errorf("load %s: %w", f, err)
			}
			break
		}
	}
	return FromEnv()
}

// FromEnv builds the configuration from the process environment only.
func FromEnv() (*Config, error) {
	r := &reader{}
	c := &Config{
		Environment:        r.str("ENVIRONMENT", ""),
		HTTPAddr:           r.str("HTTP_ADDR", ":8400"),
		PublicBaseURL:      strings.TrimRight(r.str("PUBLIC_BASE_URL", ""), "/"),
		TrustedProxyHops:   r.integer("TRUSTED_PROXY_HOPS", 0),
		CORSAllowedOrigins: r.list("CORS_ALLOWED_ORIGINS"),

		DatabaseURL:    r.str("DATABASE_URL", ""),
		DBMaxConns:     int32(r.integer("DB_MAX_CONNS", 20)),
		MigrateOnStart: r.boolean("MIGRATE_ON_START", false),

		JWTSecretKey: []byte(r.str("JWT_SECRET_KEY", "")),
		AppSecret:    []byte(r.str("APP_SECRET", "")),

		AccessTokenTTL:     r.duration("ACCESS_TOKEN_TTL", 30*time.Minute),
		RefreshIdleTTL:     r.duration("REFRESH_IDLE_TTL", 90*24*time.Hour),
		RefreshAbsoluteTTL: r.duration("REFRESH_ABSOLUTE_TTL", 365*24*time.Hour),
		RefreshReuseGrace:  r.duration("REFRESH_REUSE_GRACE", 60*time.Second),

		OTPTTL:                 r.duration("OTP_TTL", 10*time.Minute),
		OTPResendAfter:         r.duration("OTP_RESEND_AFTER", 60*time.Second),
		OTPMaxAttempts:         r.integer("OTP_MAX_ATTEMPTS", 5),
		OTPLockDuration:        r.duration("OTP_LOCK_DURATION", 15*time.Minute),
		OTPMaxSendsPerDay:      r.integer("OTP_MAX_SENDS_PER_DAY", 10),
		AuthEmailEnabled:       r.boolean("AUTH_EMAIL_ENABLED", true),
		AuthPhoneEnabled:       r.boolean("AUTH_PHONE_ENABLED", false),
		SMSAllowedCountryCodes: r.list("SMS_ALLOWED_COUNTRY_CODES"),

		MailDriver:   r.str("MAIL_DRIVER", "smtp"),
		SMTPHost:     r.str("SMTP_HOST", "localhost"),
		SMTPPort:     r.integer("SMTP_PORT", 1425),
		SMTPUsername: r.str("SMTP_USERNAME", ""),
		SMTPPassword: r.str("SMTP_PASSWORD", ""),
		SMTPTLS:      r.str("SMTP_TLS", "none"),
		MailFrom:     r.str("MAIL_FROM", "plantemoji <no-reply@plantemoji.local>"),
		SMSDriver:    r.str("SMS_DRIVER", "log"),

		BrevoAPIKey:    r.str("BREVO_API_KEY", ""),
		BrevoAPIURL:    r.str("BREVO_API_URL", ""),
		BrevoSandbox:   r.boolean("BREVO_SANDBOX", false),
		MailDailyLimit: r.integer("MAIL_DAILY_LIMIT", 0),

		FreeDiagnosesPerMonth:    r.integer("FREE_DIAGNOSES_PER_MONTH", 5),
		MaxDevicesPerAccount:     r.integer("MAX_DEVICES_PER_ACCOUNT", 1),
		DeviceOfflineAfter:       r.duration("DEVICE_OFFLINE_AFTER", 2*time.Hour),
		DeviceBindProof:          r.str("DEVICE_BIND_PROOF", BindProofNone),
		DeviceBindSeenWithin:     r.duration("DEVICE_BIND_SEEN_WITHIN", 2*time.Hour),
		DevicePrebindGrace:       r.duration("DEVICE_PREBIND_GRACE", 10*time.Minute),
		IngestMaxBatch:           r.integer("INGEST_MAX_BATCH", 500),
		IngestMaxAge:             r.duration("INGEST_MAX_AGE", 30*24*time.Hour),
		IngestFutureTolerance:    r.duration("INGEST_FUTURE_TOLERANCE", 5*time.Minute),
		UnbindRetentionDays:      r.integer("UNBIND_RETENTION_DAYS", 30),
		AccountDeletionGraceDays: r.integer("ACCOUNT_DELETION_GRACE_DAYS", 7),
		SchedulerEnabled:         r.boolean("SCHEDULER_ENABLED", true),

		LegalTermsURL:   r.str("LEGAL_TERMS_URL", ""),
		LegalPrivacyURL: r.str("LEGAL_PRIVACY_URL", ""),
		SupportURL:      r.str("SUPPORT_URL", ""),
		MinAppVersion:   r.str("MIN_APP_VERSION", "1.0.0"),

		S3Endpoint:         r.str("S3_ENDPOINT", ""),
		S3UseSSL:           r.boolean("S3_USE_SSL", true),
		S3Region:           r.str("S3_REGION", "us-east-1"),
		S3Bucket:           r.str("S3_BUCKET", ""),
		S3AccessKeyID:      r.str("S3_ACCESS_KEY_ID", ""),
		S3SecretAccessKey:  r.str("S3_SECRET_ACCESS_KEY", ""),
		S3AutoCreateBucket: r.boolean("S3_AUTO_CREATE_BUCKET", false),
		MediaPublicBaseURL: strings.TrimRight(r.str("MEDIA_PUBLIC_BASE_URL", ""), "/"),
		MediaServedByAPI:   r.boolean("MEDIA_SERVED_BY_API", false),

		IoTWorkerEnabled:   r.boolean("AWS_IOT_TELEMETRY_WORKER_ENABLED", false),
		AWSRegion:          r.str("AWS_REGION", ""),
		IoTQueueURL:        r.str("AWS_IOT_TELEMETRY_QUEUE_URL", ""),
		IoTTopicPrefix:     strings.Trim(r.str("AWS_IOT_TOPIC_PREFIX", "plantemoji-dev"), "/"),
		IoTMaxAge:          r.duration("AWS_IOT_TELEMETRY_MAX_AGE", 72*time.Hour),
		IoTBackfillMaxAge:  r.duration("AWS_IOT_TELEMETRY_BACKFILL_MAX_AGE", 7*24*time.Hour),
		IoTBatchMaxRecords: r.integer("AWS_IOT_TELEMETRY_BATCH_MAX_RECORDS", 24),
		IoTSQSWaitTime:     r.duration("AWS_IOT_SQS_WAIT_TIME", 20*time.Second),
		IoTSQSVisibility:   r.duration("AWS_IOT_SQS_VISIBILITY_TIMEOUT", 180*time.Second),
		IoTSQSMaxMessages:  r.integer("AWS_IOT_SQS_MAX_MESSAGES", 10),
		IoTSQSErrorSleep:   r.duration("AWS_IOT_SQS_ERROR_SLEEP", 5*time.Second),

		IoTLink:                 r.str("IOT_LINK", IoTLinkAWS),
		IoTDataEndpoint:         strings.TrimRight(r.str("AWS_IOT_DATA_ENDPOINT", ""), "/"),
		DisplayPublisherEnabled: r.boolean("AWS_IOT_DISPLAY_MQTT_PUBLISHER_ENABLED", false),
		DisplayPoll:             r.duration("AWS_IOT_DISPLAY_MQTT_POLL", time.Second),
		DisplayRetry:            r.duration("AWS_IOT_DISPLAY_MQTT_RETRY", 60*time.Second),
		DisplayMaxAttempts:      r.integer("AWS_IOT_DISPLAY_MQTT_MAX_ATTEMPTS", 3),
		DisplayAckTimeout:       r.duration("AWS_IOT_DISPLAY_ACK_TIMEOUT", 60*time.Second),
		DisplayAckWorkerEnabled: r.boolean("AWS_IOT_DISPLAY_ACK_WORKER_ENABLED", false),
		DisplayAckQueueURL:      r.str("AWS_IOT_DISPLAY_ACK_QUEUE_URL", ""),

		DisplayShadowEnabled:        r.boolean("AWS_IOT_BATTERY_DISPLAY_SHADOW_ENABLED", false),
		DisplayShadowScope:          r.str("AWS_IOT_BATTERY_DISPLAY_SHADOW_SCOPE", ShadowScopeAllowlist),
		DisplayShadowDeviceIDs:      r.list("AWS_IOT_BATTERY_DISPLAY_SHADOW_DEVICE_IDS"),
		DisplayShadowPoll:           r.duration("AWS_IOT_BATTERY_DISPLAY_SHADOW_POLL", 2*time.Second),
		DisplayShadowConfirm:        r.duration("AWS_IOT_BATTERY_DISPLAY_SHADOW_CONFIRM", 30*time.Second),
		DisplayShadowConfirmTimeout: r.duration("AWS_IOT_BATTERY_DISPLAY_SHADOW_CONFIRM_TIMEOUT", 24*time.Hour),

		DevToolsEnabled: r.boolean("DEV_TOOLS_ENABLED", false),
		DevToolsToken:   r.str("DEV_TOOLS_TOKEN", ""),
	}

	// Cloud Run and similar platforms pass the port in PORT; it wins over HTTP_ADDR.
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		c.HTTPAddr = ":" + port
	}
	if err := c.LogLevel.UnmarshalText([]byte(r.str("LOG_LEVEL", "info"))); err != nil {
		r.fail("LOG_LEVEL", err)
	}
	for _, v := range r.list("DB_ALLOWED_SCHEMA_VERSIONS") {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			r.fail("DB_ALLOWED_SCHEMA_VERSIONS", err)
			continue
		}
		c.DBAllowedSchemaVersions = append(c.DBAllowedSchemaVersions, n)
	}
	if err := errors.Join(r.errs...); err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate checks the rules that keep an unsafe configuration from starting.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if !slices.Contains([]string{EnvLocal, EnvTest, EnvStaging, EnvProduction}, c.Environment) {
		bad("ENVIRONMENT must be one of local, test, staging, production (got %q)", c.Environment)
	}
	if c.DatabaseURL == "" {
		bad("DATABASE_URL is required")
	}
	if len(c.JWTSecretKey) < 32 {
		bad("JWT_SECRET_KEY must be at least 32 bytes")
	}
	if len(c.AppSecret) < 32 {
		bad("APP_SECRET must be at least 32 bytes")
	}
	if !c.AuthEmailEnabled && !c.AuthPhoneEnabled {
		bad("at least one of AUTH_EMAIL_ENABLED and AUTH_PHONE_ENABLED must be true")
	}
	if c.AuthPhoneEnabled && len(c.SMSAllowedCountryCodes) == 0 {
		bad("AUTH_PHONE_ENABLED needs SMS_ALLOWED_COUNTRY_CODES (for example 1,49,86)")
	}
	if !slices.Contains([]string{"smtp", "log", "brevo"}, c.MailDriver) {
		bad("MAIL_DRIVER must be smtp, brevo or log (got %q)", c.MailDriver)
	}
	if c.MailDriver == "brevo" && c.BrevoAPIKey == "" {
		bad("MAIL_DRIVER=brevo needs BREVO_API_KEY")
	}
	if c.MailDailyLimit < 0 {
		bad("MAIL_DAILY_LIMIT must not be negative")
	}
	if !slices.Contains([]string{"none", "starttls", "tls"}, c.SMTPTLS) {
		bad("SMTP_TLS must be none, starttls or tls (got %q)", c.SMTPTLS)
	}
	if c.SMSDriver != "log" {
		bad("SMS_DRIVER must be log until an SMS provider is integrated (got %q)", c.SMSDriver)
	}
	if !slices.Contains([]string{BindProofClaimCode, BindProofNone}, c.DeviceBindProof) {
		bad("DEVICE_BIND_PROOF must be claim_code or none (got %q)", c.DeviceBindProof)
	}
	if c.OTPMaxAttempts < 1 || c.OTPMaxSendsPerDay < 1 {
		bad("OTP_MAX_ATTEMPTS and OTP_MAX_SENDS_PER_DAY must be at least 1")
	}
	if c.FreeDiagnosesPerMonth < 0 {
		bad("FREE_DIAGNOSES_PER_MONTH must not be negative")
	}
	if c.MaxDevicesPerAccount < 1 {
		bad("MAX_DEVICES_PER_ACCOUNT must be at least 1")
	}
	if c.DeviceBindSeenWithin < 0 || c.DevicePrebindGrace < 0 {
		bad("DEVICE_BIND_SEEN_WITHIN and DEVICE_PREBIND_GRACE must not be negative")
	}
	if !topicPrefix.MatchString(c.IoTTopicPrefix) {
		bad("AWS_IOT_TOPIC_PREFIX must be one topic level such as plantie-prod (got %q)", c.IoTTopicPrefix)
	}
	if c.IoTBatchMaxRecords < 1 || c.IoTBatchMaxRecords > 500 || c.IoTMaxAge <= 0 || c.IoTBackfillMaxAge <= 0 {
		bad("AWS_IOT_TELEMETRY_BATCH_MAX_RECORDS must be 1 to 500, and the two maximum ages positive")
	}
	if c.IoTWorkerEnabled {
		if c.AWSRegion == "" || c.IoTQueueURL == "" {
			bad("AWS_IOT_TELEMETRY_WORKER_ENABLED needs AWS_REGION and AWS_IOT_TELEMETRY_QUEUE_URL")
		}
		if c.IoTSQSWaitTime < 0 || c.IoTSQSWaitTime > 20*time.Second || c.IoTSQSMaxMessages < 1 || c.IoTSQSMaxMessages > 10 ||
			c.IoTSQSVisibility < time.Second || c.IoTSQSVisibility > 12*time.Hour {
			bad("AWS_IOT_SQS_WAIT_TIME must be 0 to 20s, AWS_IOT_SQS_MAX_MESSAGES 1 to 10, AWS_IOT_SQS_VISIBILITY_TIMEOUT 1s to 12h")
		}
	}
	c.validateDownlink(bad)
	if c.IngestMaxBatch < 1 || c.IngestMaxBatch > 500 {
		bad("INGEST_MAX_BATCH must be between 1 and 500 (the API contract's limit)")
	}
	if c.UnbindRetentionDays < 0 || c.AccountDeletionGraceDays < 0 {
		bad("UNBIND_RETENTION_DAYS and ACCOUNT_DELETION_GRACE_DAYS must not be negative")
	}
	if c.MigrateOnStart && c.Environment != EnvLocal && c.Environment != EnvTest {
		bad("MIGRATE_ON_START is allowed only when ENVIRONMENT is local or test; run `server migrate up` as a deploy step")
	}
	if c.DevToolsEnabled && c.DevToolsToken == "" {
		bad("DEV_TOOLS_ENABLED needs DEV_TOOLS_TOKEN")
	}

	if c.IsProduction() {
		if c.DevToolsEnabled {
			bad("DEV_TOOLS_ENABLED must be false in production")
		}
		if strings.HasPrefix(string(c.JWTSecretKey), "local-dev-") || strings.HasPrefix(string(c.AppSecret), "local-dev-") {
			bad("JWT_SECRET_KEY and APP_SECRET still hold the local example values")
		}
		if c.AuthEmailEnabled && c.MailDriver == "log" {
			bad("MAIL_DRIVER=log would write sign-in codes to the log instead of sending them; not allowed in production")
		}
		if c.AuthPhoneEnabled && c.SMSDriver == "log" {
			bad("SMS_DRIVER=log would write sign-in codes to the log instead of sending them; not allowed in production")
		}
		if c.S3AutoCreateBucket {
			bad("S3_AUTO_CREATE_BUCKET must be false in production")
		}
	}
	return errors.Join(errs...)
}

// validateDownlink checks the settings for what the server sends to monitors.
func (c *Config) validateDownlink(bad func(format string, args ...any)) {
	if c.IoTLink != IoTLinkAWS && c.IoTLink != IoTLinkSimulated {
		bad("IOT_LINK must be aws or simulated (got %q)", c.IoTLink)
	}
	if c.IoTLink == IoTLinkSimulated && !c.DevToolsEnabled {
		bad("IOT_LINK=simulated is the developer tools' stand-in for AWS IoT and needs DEV_TOOLS_ENABLED")
	}
	if c.DisplayPoll <= 0 || c.DisplayRetry <= 0 || c.DisplayAckTimeout <= 0 || c.DisplayMaxAttempts < 1 {
		bad("AWS_IOT_DISPLAY_MQTT_POLL, AWS_IOT_DISPLAY_MQTT_RETRY and AWS_IOT_DISPLAY_ACK_TIMEOUT must be positive, AWS_IOT_DISPLAY_MQTT_MAX_ATTEMPTS at least 1")
	}
	if c.DisplayShadowPoll <= 0 || c.DisplayShadowConfirm <= 0 || c.DisplayShadowConfirmTimeout <= 0 {
		bad("AWS_IOT_BATTERY_DISPLAY_SHADOW_POLL, _CONFIRM and _CONFIRM_TIMEOUT must be positive")
	}
	if c.SendsToMonitors() && c.IoTLink == IoTLinkAWS {
		if c.AWSRegion == "" || c.IoTDataEndpoint == "" {
			bad("sending to monitors (AWS_IOT_DISPLAY_MQTT_PUBLISHER_ENABLED, AWS_IOT_BATTERY_DISPLAY_SHADOW_ENABLED) needs AWS_REGION and AWS_IOT_DATA_ENDPOINT")
		}
		if strings.HasPrefix(c.IoTDataEndpoint, "http://") {
			bad("AWS_IOT_DATA_ENDPOINT must be a host name or an https URL")
		}
	}
	if c.DisplayAckWorkerEnabled && c.IoTLink == IoTLinkAWS && (c.AWSRegion == "" || c.DisplayAckQueueURL == "") {
		bad("AWS_IOT_DISPLAY_ACK_WORKER_ENABLED needs AWS_REGION and AWS_IOT_DISPLAY_ACK_QUEUE_URL")
	}
	if c.DisplayShadowEnabled {
		switch c.DisplayShadowScope {
		case ShadowScopeAllowlist:
			if len(c.DisplayShadowDeviceIDs) == 0 {
				bad("AWS_IOT_BATTERY_DISPLAY_SHADOW_SCOPE=allowlist needs AWS_IOT_BATTERY_DISPLAY_SHADOW_DEVICE_IDS")
			}
		case ShadowScopeEnvironment:
			if len(c.DisplayShadowDeviceIDs) > 0 {
				bad("AWS_IOT_BATTERY_DISPLAY_SHADOW_DEVICE_IDS must be empty when the scope is environment")
			}
		default:
			bad("AWS_IOT_BATTERY_DISPLAY_SHADOW_SCOPE must be allowlist or environment (got %q)", c.DisplayShadowScope)
		}
		// AWS IoT allows 64 characters for the name of a shadow.
		if len(c.DisplayShadowName()) > 64 {
			bad("AWS_IOT_TOPIC_PREFIX is too long for the shadow name %q (64 characters at most)", c.DisplayShadowName())
		}
	}
}

// How monitors are reached.
const (
	IoTLinkAWS       = "aws"
	IoTLinkSimulated = "simulated"
)

// Which monitors get the battery shadow.
const (
	ShadowScopeAllowlist   = "allowlist"
	ShadowScopeEnvironment = "environment"
)

// SendsToMonitors reports whether anything is configured to be sent to monitors.
func (c *Config) SendsToMonitors() bool { return c.DisplayPublisherEnabled || c.DisplayShadowEnabled }

// DisplayShadowName is the named shadow a battery-powered monitor reads its face from.
func (c *Config) DisplayShadowName() string { return c.IoTTopicPrefix + "-display" }

// DisplayShadowFor reports whether the monitor with this id is given the battery shadow.
func (c *Config) DisplayShadowFor(deviceID string) bool {
	if !c.DisplayShadowEnabled {
		return false
	}
	return c.DisplayShadowScope == ShadowScopeEnvironment || slices.Contains(c.DisplayShadowDeviceIDs, deviceID)
}

// reader collects parse errors so that all of them are reported at once.
type reader struct{ errs []error }

func (r *reader) fail(key string, err error) {
	r.errs = append(r.errs, fmt.Errorf("%s: %w", key, err))
}

func (r *reader) str(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func (r *reader) integer(key string, def int) int {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.fail(key, err)
		return def
	}
	return n
}

func (r *reader) boolean(key string, def bool) bool {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		r.fail(key, err)
		return def
	}
	return b
}

func (r *reader) duration(key string, def time.Duration) time.Duration {
	v := r.str(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		r.fail(key, err)
		return def
	}
	if d <= 0 {
		r.fail(key, errors.New("must be positive"))
		return def
	}
	return d
}

func (r *reader) list(key string) []string {
	var out []string
	for _, p := range strings.Split(r.str(key, ""), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
