package config

import (
	"strings"
	"testing"
	"time"
)

func valid() *Config {
	return &Config{
		Environment:          EnvLocal,
		DatabaseURL:          "postgres://x",
		JWTSecretKey:         []byte(strings.Repeat("j", 32)),
		AppSecret:            []byte(strings.Repeat("a", 32)),
		AuthEmailEnabled:     true,
		MailDriver:           "smtp",
		SMTPTLS:              "none",
		SMSDriver:            "log",
		DeviceBindProof:      BindProofNone,
		IoTTopicPrefix:       "plantie-dev",
		IoTMaxAge:            72 * time.Hour,
		IoTBackfillMaxAge:    7 * 24 * time.Hour,
		IoTBatchMaxRecords:   24,
		IoTLink:              IoTLinkAWS,
		DisplayPoll:          time.Second,
		DisplayRetry:         time.Minute,
		DisplayMaxAttempts:   3,
		DisplayAckTimeout:    time.Minute,
		DisplayShadowScope:   ShadowScopeAllowlist,
		DisplayShadowPoll:    2 * time.Second,
		DisplayShadowConfirm: 30 * time.Second,

		DisplayShadowConfirmTimeout: 24 * time.Hour,

		OTPMaxAttempts:        5,
		OTPMaxSendsPerDay:     10,
		MaxDevicesPerAccount:  1,
		IngestMaxBatch:        500,
		FreeDiagnosesPerMonth: 5,
	}
}

func TestValidateAcceptsASaneConfiguration(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatal(err)
	}
	prod := valid()
	prod.Environment = EnvProduction
	if err := prod.Validate(); err != nil {
		t.Fatalf("a sane production configuration was refused: %v", err)
	}
}

// Each of these would be unsafe or silently broken; the server must refuse to start.
func TestValidateRefusesUnsafeConfigurations(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"unknown environment", func(c *Config) { c.Environment = "prod" }, "ENVIRONMENT"},
		{"missing environment", func(c *Config) { c.Environment = "" }, "ENVIRONMENT"},
		{"short JWT secret", func(c *Config) { c.JWTSecretKey = []byte("short") }, "JWT_SECRET_KEY"},
		{"short app secret", func(c *Config) { c.AppSecret = []byte("short") }, "APP_SECRET"},
		{"no sign-in method", func(c *Config) { c.AuthEmailEnabled = false }, "AUTH_EMAIL_ENABLED"},
		{"phone without country list", func(c *Config) { c.AuthPhoneEnabled = true }, "SMS_ALLOWED_COUNTRY_CODES"},
		{"migrate on start outside local", func(c *Config) { c.Environment = EnvStaging; c.MigrateOnStart = true }, "MIGRATE_ON_START"},
		{"dev tools without a token", func(c *Config) { c.DevToolsEnabled = true }, "DEV_TOOLS_TOKEN"},
		{"batch above the contract", func(c *Config) { c.IngestMaxBatch = 501 }, "INGEST_MAX_BATCH"},
		{"unknown bind proof", func(c *Config) { c.DeviceBindProof = "trust_me" }, "DEVICE_BIND_PROOF"},
		// Sending to monitors: nothing goes out without saying where to, and the stand-in for
		// AWS IoT exists only next to the developer tools.
		{"publisher without a data endpoint", func(c *Config) { c.DisplayPublisherEnabled = true; c.AWSRegion = "eu-central-1" }, "AWS_IOT_DATA_ENDPOINT"},
		{"shadow without a region", func(c *Config) {
			c.DisplayShadowEnabled, c.DisplayShadowScope, c.IoTDataEndpoint = true, ShadowScopeEnvironment, "x-ats.iot.eu-central-1.amazonaws.com"
		}, "AWS_REGION"},
		{"plain http data endpoint", func(c *Config) {
			c.DisplayPublisherEnabled, c.AWSRegion, c.IoTDataEndpoint = true, "eu-central-1", "http://example.test"
		}, "https"},
		{"simulated link without developer tools", func(c *Config) { c.IoTLink = IoTLinkSimulated }, "IOT_LINK"},
		{"unknown link", func(c *Config) { c.IoTLink = "mqtt" }, "IOT_LINK"},
		{"ack worker without a queue", func(c *Config) { c.DisplayAckWorkerEnabled = true; c.AWSRegion = "eu-central-1" }, "AWS_IOT_DISPLAY_ACK_QUEUE_URL"},
		{"shadow allowlist without ids", func(c *Config) {
			c.DisplayShadowEnabled, c.AWSRegion, c.IoTDataEndpoint = true, "eu-central-1", "x-ats.iot.eu-central-1.amazonaws.com"
		}, "AWS_IOT_BATTERY_DISPLAY_SHADOW_DEVICE_IDS"},
		{"shadow for everyone with a list", func(c *Config) {
			c.DisplayShadowEnabled, c.DisplayShadowScope, c.DisplayShadowDeviceIDs = true, ShadowScopeEnvironment, []string{"Plantiemoji-000001"}
			c.AWSRegion, c.IoTDataEndpoint = "eu-central-1", "x-ats.iot.eu-central-1.amazonaws.com"
		}, "must be empty"},
		{"no attempts", func(c *Config) { c.DisplayMaxAttempts = 0 }, "AWS_IOT_DISPLAY_MQTT_MAX_ATTEMPTS"},
		{"an unknown mail driver", func(c *Config) { c.MailDriver = "sendmail" }, "MAIL_DRIVER"},
		{"brevo without a key", func(c *Config) { c.MailDriver = "brevo" }, "BREVO_API_KEY"},
		{"a negative mail ceiling", func(c *Config) { c.MailDailyLimit = -1 }, "MAIL_DAILY_LIMIT"},

		{"production: dev tools", func(c *Config) { c.Environment = EnvProduction; c.DevToolsEnabled = true; c.DevToolsToken = "t" }, "DEV_TOOLS_ENABLED"},
		{"production: example secrets", func(c *Config) {
			c.Environment = EnvProduction
			c.JWTSecretKey = []byte("local-dev-jwt-secret-key-change-me-0123456789")
		}, "example values"},
		{"production: codes written to the log", func(c *Config) { c.Environment = EnvProduction; c.MailDriver = "log" }, "MAIL_DRIVER"},
		{"production: SMS codes written to the log", func(c *Config) {
			c.Environment = EnvProduction
			c.AuthPhoneEnabled = true
			c.SMSAllowedCountryCodes = []string{"49"}
		}, "SMS_DRIVER"},
		{"queue worker without a queue", func(c *Config) { c.IoTWorkerEnabled = true }, "AWS_IOT_TELEMETRY_QUEUE_URL"},
		{"topic prefix with a slash", func(c *Config) { c.IoTTopicPrefix = "plantie/prod" }, "AWS_IOT_TOPIC_PREFIX"},
		{"negative bind window", func(c *Config) { c.DeviceBindSeenWithin = -time.Minute }, "DEVICE_BIND_SEEN_WITHIN"},
		{"production: auto-created public bucket", func(c *Config) { c.Environment = EnvProduction; c.S3AutoCreateBucket = true }, "S3_AUTO_CREATE_BUCKET"},
	}
	for _, c := range cases {
		cfg := valid()
		c.change(cfg)
		err := cfg.Validate()
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error does not mention %s: %v", c.name, c.want, err)
		}
	}
}

func TestFromEnvReportsAllProblemsAtOnce(t *testing.T) {
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("JWT_SECRET_KEY", strings.Repeat("j", 32))
	t.Setenv("APP_SECRET", strings.Repeat("a", 32))
	t.Setenv("PORT", "9000")
	t.Setenv("CORS_ALLOWED_ORIGINS", " https://a.example , https://b.example ")
	t.Setenv("DB_ALLOWED_SCHEMA_VERSIONS", "6, 7")
	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPAddr != ":9000" || len(cfg.CORSAllowedOrigins) != 2 || cfg.CORSAllowedOrigins[1] != "https://b.example" {
		t.Errorf("addr %q origins %v", cfg.HTTPAddr, cfg.CORSAllowedOrigins)
	}
	if len(cfg.DBAllowedSchemaVersions) != 2 || cfg.DBAllowedSchemaVersions[1] != 7 || cfg.FreeDiagnosesPerMonth != 5 {
		t.Errorf("versions %v, free diagnoses %d", cfg.DBAllowedSchemaVersions, cfg.FreeDiagnosesPerMonth)
	}

	t.Setenv("OTP_TTL", "soon")
	t.Setenv("SMTP_PORT", "abc")
	_, err = FromEnv()
	if err == nil || !strings.Contains(err.Error(), "OTP_TTL") || !strings.Contains(err.Error(), "SMTP_PORT") {
		t.Errorf("both bad values should be reported together: %v", err)
	}
}
