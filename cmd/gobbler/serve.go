package main

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/kaecyra/gobbler/internal/auth"
	"github.com/kaecyra/gobbler/internal/config"
	"github.com/kaecyra/gobbler/internal/db"
	"github.com/kaecyra/gobbler/internal/llm/router"
	"github.com/kaecyra/gobbler/internal/llmusage"
	"github.com/kaecyra/gobbler/internal/mail"
	"github.com/kaecyra/gobbler/internal/media"
	"github.com/kaecyra/gobbler/internal/picture"
	"github.com/kaecyra/gobbler/internal/ratelimit"
	"github.com/kaecyra/gobbler/internal/session"
	"github.com/kaecyra/gobbler/internal/web"
	"github.com/kaecyra/gobbler/internal/web/layout"
	"github.com/kaecyra/gobbler/internal/web/settings"
	"github.com/kaecyra/gobbler/internal/web/signin"
)

// listenFunc opens the listener for addr; a parameter so tests can observe
// whether serve got as far as listening.
type listenFunc func(ctx context.Context, addr string) (net.Listener, error)

func tcpListen(ctx context.Context, addr string) (net.Listener, error) {
	return (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
}

// serveCommand loads configuration, opens the database, applies migrations and
// only then starts the HTTP server. It returns when the signal-cancelled
// context ends, after in-flight requests drain.
var serveCommand = command{
	name:    "serve",
	summary: "run the web server",
	run: func(ctx context.Context, _ []string) error {
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.Server.LogLevel})))
		cfg.LogIgnored(ctx, slog.Default())
		return serve(ctx, cfg, db.Migrations(), tcpListen)
	},
}

// serve opens the database and applies the migrations in fsys. A failed
// migration returns before anything listens (ADR-00002 obligation 4).
func serve(ctx context.Context, cfg config.Config, migrations fs.FS, listen listenFunc) error {
	d, err := db.Open(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		if err := d.Close(); err != nil {
			slog.WarnContext(ctx, "close database", "error", err.Error())
		}
	}()
	if err := db.Migrate(ctx, d, migrations); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}

	pictureMedia, err := media.New(cfg)
	if err != nil {
		return fmt.Errorf("open media storage: %w", err)
	}
	// The Deployment page lists the settings integrations register: the LLM
	// (ADR-00056) and mail (ADR-00055).
	integrationSettings, err := openSettings(ctx, cfg, d, slog.Default())
	if err != nil {
		return err
	}

	// The backup's status is read from its task's runs (ADR-00061).
	backups := backupStatuses(cfg, d)
	deps := web.Deps{Config: cfg, DB: d, Media: pictureMedia, Backup: backups, BackupSecrets: backupSecrets(cfg)}
	// The LLM is read from the same settings on every call, so a change on the
	// Deployment page is in force on the next one (ADR-00056).
	//
	// Every call is recorded with its cost, and the model prices are synced
	// daily from OpenRouter by a maintenance task (ADR-00058).
	usage := llmusage.New(d, llmusage.Configured{Values: integrationSettings})
	llmRouter := router.New(integrationSettings, slog.Default(), router.WithRecorder(usage))
	deps.LLM = llmRouter
	// A YouTube link's description is read through the Data API with the key an
	// operator saves on the same page (ADR-00054); with none the lookup is off.
	deps.Descriptions = newDescriptions(cfg, integrationSettings, slog.Default())
	priceSyncer := llmusage.NewSyncer(usage, cfg.LLMUsage.OpenRouterURL, slog.Default())
	deps.LLMUsage, deps.PriceSync = usage, priceSyncer
	// The Features panel reads the same settings, with the checks the mailer
	// and the router make, to say what is on; its sign-up switch is the
	// household setting of ADR-00060.
	deps.Integrations = settings.Integrations{Store: integrationSettings, Features: integrationSettings, Sections: []settings.Section{
		settings.LLMSection(settings.LLMDeps{Values: integrationSettings, Models: llmRouter}),
		settings.MailSection(),
		settings.YouTubeSection(),
	}}
	completer, err := newCompleter(d, llmRouter, slog.Default())
	if err != nil {
		return err
	}
	// The maintenance runner runs every task maintenanceTasks registers, one at
	// a time.
	// The Deployment page lists them with Run now (ADR-00061).
	maintenanceRunner, err := startMaintenance(ctx, taskDeps{
		cfg: cfg, db: d, pictures: picture.NewReaper(pictureMedia, slog.Default()), prices: priceSyncer, completer: completer,
	})
	if err != nil {
		return err
	}
	defer maintenanceRunner.Stop() // before the database closes
	deps.Integrations.Maintenance = maintenanceRunner
	deps.CompleteIngredients = completeQueued(completer, maintenanceRunner, slog.Default())
	// The health check reports each task's state beside the backup's, for
	// monitoring to poll (ADR-00063).
	deps.HealthDetails = settings.HealthDetails(backups, maintenanceRunner, slog.Default())
	deps.Mail = mail.NewMailer(integrationSettings, ratelimit.New(cfg.Mail.Rate, cfg.Mail.Burst, time.Now), cfg.OIDC.PublicBaseURL, slog.Default())
	var authOpts []auth.Option
	if cfg.OIDC.Configured() {
		if deps.Sessions, deps.SignIn, err = newSignIn(cfg, d); err != nil {
			return err
		}
		authOpts = append(authOpts, auth.WithSessions(deps.Sessions, layout.SignInPath))
	}
	if deps.Auth, err = auth.New(cfg, authOpts...); err != nil {
		return err
	}
	if deps.Avatars, err = startAvatars(ctx, cfg, d); err != nil {
		return err
	}
	defer deps.Avatars.Wait() // before the database closes
	handler, err := web.New(deps)
	if err != nil {
		return err
	}
	ln, err := listen(ctx, cfg.Server.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", cfg.Server.ListenAddr, err)
	}
	slog.InfoContext(ctx, "listening", "addr", ln.Addr().String())
	return web.Serve(ctx, ln, handler)
}

// newSignIn builds the session store and sign-in from the configuration
// (ADR-00030). Call it only when sign-in is configured.
func newSignIn(cfg config.Config, d *sql.DB) (*session.Store, *signin.Service, error) {
	sessions, err := session.New(d, cfg.Session.Lifetime)
	if err != nil {
		return nil, nil, err
	}
	s, err := signin.New(signin.Settings{
		Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.OIDC.ClientSecret.Reveal(),
		PublicBaseURL: cfg.OIDC.PublicBaseURL, Lifetime: cfg.Session.Lifetime,
	}, sessions)
	if err != nil {
		return nil, nil, err
	}
	return sessions, s, nil
}
