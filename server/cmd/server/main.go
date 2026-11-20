// Command server is the plantemoji backend.
//
//	server serve            run the API (and the background sweeps when SCHEDULER_ENABLED)
//	server migrate up       apply database migrations; the deploy step
//	server migrate status   list migrations and whether they are applied
//	server seed             load translations and plant species; safe to re-run
//	server sweep <name>     run one background sweep now and exit
//	server version          print the build version
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	// Time zones are part of the product (allowance months, history days, reminders):
	// carry the zone database in the binary instead of relying on the host image.
	_ "time/tzdata"

	"github.com/Sephirot-Yesod/plantie-game/server/internal/awsiot"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/devtools"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/httpx"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/i18n"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/iotingest"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/blob"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/clock"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/config"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/notify"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/pg"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/ratelimit"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/platform/scheduler"
	"github.com/Sephirot-Yesod/plantie-game/server/internal/server"
	"github.com/Sephirot-Yesod/plantie-game/server/migrations"
	"github.com/Sephirot-Yesod/plantie-game/server/seed"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `usage: server <command>

  serve            run the API (default)
  migrate up       apply database migrations
  migrate status   list migrations
  seed             load translations and plant species
  sweep <name>     run one background sweep now
  check-mail       ask the mail provider to validate a message; nothing is delivered
  version          print the build version
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "server:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	command := "serve"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch command {
	case "serve":
		return serve(ctx)
	case "migrate":
		return migrate(ctx, args)
	case "seed":
		return runSeed(ctx)
	case "sweep":
		return runSweep(ctx, args)
	case "check-mail":
		cfg, err := config.Load()
		if err != nil {
			return fmt.Errorf("configuration:\n%w", err)
		}
		summary, err := checkMail(ctx, cfg)
		if err != nil {
			return err
		}
		fmt.Println(summary)
		return nil
	case "version":
		fmt.Println(version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	default:
		fmt.Fprint(os.Stderr, usage)
		return fmt.Errorf("unknown command %q", command)
	}
}

// boot loads the configuration and connects to the database.
func boot(ctx context.Context) (*config.Config, *slog.Logger, *pg.DB, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("configuration:\n%w", err)
	}
	logger := newLogger(os.Stdout, cfg.LogLevel, onGoogleCloud())
	slog.SetDefault(logger)

	pool, err := pg.Open(ctx, cfg.DatabaseURL, cfg.DBMaxConns)
	if err != nil {
		return nil, nil, nil, err
	}
	return cfg, logger, pg.New(pool), nil
}

func migrate(ctx context.Context, args []string) error {
	if len(args) != 1 || (args[0] != "up" && args[0] != "status") {
		return errors.New("usage: server migrate up | server migrate status")
	}
	_, logger, database, err := boot(ctx)
	if err != nil {
		return err
	}
	defer database.Pool.Close()

	if args[0] == "status" {
		lines, err := migrations.Status(ctx, database.Pool)
		if err != nil {
			return err
		}
		for _, l := range lines {
			state := "pending"
			if l.Applied {
				state = "applied " + l.AppliedAt.UTC().Format(time.RFC3339)
			}
			fmt.Printf("%05d  %-28s %s\n", l.Version, l.Name, state)
		}
		return nil
	}

	applied, err := migrations.Up(ctx, database.Pool, logger, clock.System{}.Now())
	if err != nil {
		return err
	}
	logger.Info("migrations applied", "count", len(applied), "files", applied)
	return nil
}

func runSeed(ctx context.Context) error {
	cfg, logger, database, err := boot(ctx)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	if err := migrations.Check(ctx, database.Pool, cfg.DBAllowedSchemaVersions); err != nil {
		return err
	}
	return seed.Apply(ctx, database, logger, clock.System{}.Now())
}

// assemble builds the application and its scheduler from a booted configuration. It is
// shared by `serve` and `sweep`.
func assemble(ctx context.Context, cfg *config.Config, logger *slog.Logger, database *pg.DB) (*server.App, *scheduler.Runner, error) {
	// The server never runs against a schema it was not built for.
	if err := migrations.Check(ctx, database.Pool, cfg.DBAllowedSchemaVersions); err != nil {
		return nil, nil, err
	}
	tools, err := devtools.Setup(ctx, cfg, database, logger)
	if err != nil {
		return nil, nil, err
	}
	clk := tools.Clock()
	if err := migrations.EnsurePartitions(ctx, database.Pool, clk.Now()); err != nil {
		return nil, nil, err
	}
	catalog, err := i18n.NewCatalog(ctx, database, logger)
	if err != nil {
		return nil, nil, err
	}
	go catalog.Run(ctx, time.Minute)

	deps := server.Deps{
		Cfg: cfg, Log: logger, DB: database, Clock: clk, Catalog: catalog,
		Notifier: tools.WrapNotifier(newNotifier(cfg, logger, &ratelimit.Limiter{DB: database, Clock: clk})),
		Version:  version,
	}
	// The way to the monitors: AWS IoT's data endpoint, or the developer tools' stand-in.
	switch {
	case cfg.IoTLink == config.IoTLinkSimulated:
		deps.IoTLink = tools.Link()
	case cfg.SendsToMonitors():
		link, err := awsiot.New(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		deps.IoTLink = link
	}
	if cfg.StorageConfigured() {
		store, err := blob.NewS3(ctx, cfg, logger)
		if err != nil {
			return nil, nil, err
		}
		deps.Blobs = store
	} else {
		logger.Warn("object storage is not configured (S3_ENDPOINT, S3_BUCKET): profile pictures are unavailable")
	}
	app, err := server.New(deps)
	if err != nil {
		return nil, nil, err
	}
	runner := scheduler.New(database, clk, logger)
	for _, sweep := range app.Sweeps() {
		runner.Register(sweep)
	}
	tools.Mount(app, runner)
	return app, runner, nil
}

func newNotifier(cfg *config.Config, logger *slog.Logger, limiter *ratelimit.Limiter) notify.Notifier {
	logDriver := notify.Log{Logger: logger}
	router := notify.Router{Email: logDriver, SMS: logDriver}
	switch cfg.MailDriver {
	case "smtp":
		router.Email = notify.SMTP{
			Host: cfg.SMTPHost, Port: cfg.SMTPPort, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword,
			TLS: cfg.SMTPTLS, From: cfg.MailFrom, Timeout: 5 * time.Second,
		}
	case "brevo":
		var email notify.Notifier = notify.Brevo{APIKey: cfg.BrevoAPIKey, From: cfg.MailFrom, URL: cfg.BrevoAPIURL, Sandbox: cfg.BrevoSandbox}
		if cfg.MailDailyLimit > 0 {
			// A ceiling for an environment that shares its mail account with another product.
			rule := ratelimit.Rule{Max: cfg.MailDailyLimit, Window: 24 * time.Hour}
			email = notify.Limited{Next: email, Allow: func(ctx context.Context) error {
				return limiter.Allow(ctx, "mail:total", rule, httpx.CodeRateLimited)
			}}
		}
		// A real provider is never asked to mail an address that cannot exist: it would
		// bounce, and test addresses are the normal case in a test environment.
		router.Email = notify.SkipReserved{Next: email, Log: logger}
	}
	return router
}

func runSweep(ctx context.Context, args []string) error {
	cfg, logger, database, err := boot(ctx)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	_, runner, err := assemble(ctx, cfg, logger, database)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: server sweep <name>   (one of %v)", runner.Names())
	}
	summary, err := runner.RunOnce(ctx, args[0])
	if err != nil {
		return err
	}
	fmt.Println(summary)
	return nil
}

func serve(ctx context.Context) error {
	cfg, logger, database, err := boot(ctx)
	if err != nil {
		return err
	}
	defer database.Pool.Close()

	if cfg.MigrateOnStart {
		systemNow := clock.System{}.Now()
		if _, err := migrations.Up(ctx, database.Pool, logger, systemNow); err != nil {
			return err
		}
		if err := seed.Apply(ctx, database, logger, systemNow); err != nil {
			return err
		}
	}
	app, runner, err := assemble(ctx, cfg, logger, database)
	if err != nil {
		return err
	}
	if cfg.SchedulerEnabled {
		runner.Start(ctx)
	}
	// The monitors report through AWS IoT; this reads the queue its rule writes to.
	if cfg.IoTWorkerEnabled {
		queue, err := iotingest.NewSQS(ctx, cfg, cfg.IoTQueueURL)
		if err != nil {
			return err
		}
		setup, err := queue.Check(ctx, cfg.DevicePrebindGrace)
		if err != nil {
			return err
		}
		logger.Info("device message queue is ready", "max_receive_count", setup.MaxReceiveCount)
		worker := &iotingest.Worker{Name: "device message", Queue: queue, Handler: app.IoT.Handler(), Log: logger, ErrorSleep: cfg.IoTSQSErrorSleep}
		go worker.Run(ctx)
	}
	// The other direction: what the face on a monitor shows. Monitors that are plugged in
	// acknowledge what they were sent, through a queue of its own.
	app.Display.Run(ctx)
	if cfg.DisplayAckWorkerEnabled && cfg.IoTLink == config.IoTLinkAWS {
		queue, err := iotingest.NewSQS(ctx, cfg, cfg.DisplayAckQueueURL)
		if err != nil {
			return err
		}
		setup, err := queue.Check(ctx, 0)
		if err != nil {
			return err
		}
		logger.Info("display acknowledgement queue is ready", "max_receive_count", setup.MaxReceiveCount)
		worker := &iotingest.Worker{
			Name: "display acknowledgement", Queue: queue, Handler: iotingest.AckHandler(app.Display), Log: logger,
			ErrorSleep: cfg.IoTSQSErrorSleep,
		}
		go worker.Run(ctx)
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           app.Handler,
		ReadHeaderTimeout: 15 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.HTTPAddr, "environment", cfg.Environment, "version", version,
			"developer_tools", devtools.Compiled && cfg.DevToolsEnabled, "scheduler", cfg.SchedulerEnabled,
			"device_message_worker", cfg.IoTWorkerEnabled, "display_publisher", cfg.DisplayPublisherEnabled && app.Display.Link != nil,
			"display_shadow", cfg.DisplayShadowEnabled && app.Display.Link != nil)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	// Cloud Run gives 10 s after SIGTERM.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	logger.Info("shutting down")
	return srv.Shutdown(shutdownCtx)
}
