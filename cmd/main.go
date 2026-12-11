// Command overleaf-sync connects an Overleaf instance to what the cloud self-service portal grants in LaTeX: os-mgt-api answers per person (root admins, and whoever an auto-approve budget grants LaTeX at once), with the compile time, AI assistant and storage of their most generous budget. Overleaf asks its access hook (HOOK_TOKEN) at login and while a person is active; the answer carries the person's settings, which Overleaf writes to the account itself, and at login, with LLM_USER_KEY_URL, the person's LLM key from llm-management-api against the ID token of that login. A full run over the accounts at start and every SYNC_INTERVAL reads and counts; after it, the cleanup (package accounts, with NOTIFY_URL) warns about projects nobody touched for three months, soft-deletes them three months after a warning the notification service took, and deletes accounts without access and without projects, through Overleaf's own deletion (the fork's cleanup API); CLEANUP_DRY_RUN (default on) only counts.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/logging"
	"github.com/pfisterer/cloud-self-service-golib/loop"
	"github.com/pfisterer/cloud-self-service-golib/retry"
	"github.com/pfisterer/overleaf-sync/internal/accounts"
	"github.com/pfisterer/overleaf-sync/internal/config"
	"github.com/pfisterer/overleaf-sync/internal/hook"
	"github.com/pfisterer/overleaf-sync/internal/llmkey"
	"github.com/pfisterer/overleaf-sync/internal/notify"
	"github.com/pfisterer/overleaf-sync/internal/osmgt"
	"github.com/pfisterer/overleaf-sync/internal/overleaf"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"
)

// version is set at build time (-ldflags "-X main.version=…").
var version = "dev"

func main() {
	cfg, cfgErr := config.Load()
	logger, log := logging.Init(cfg.DevMode)
	defer func() { _ = logger.Sync() }()
	if cfgErr != nil {
		log.Fatalw("invalid configuration", "error", cfgErr)
	}
	log.Infow("overleaf-sync starting", append([]any{"version", version}, cfg.LogFields()...)...)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mc, err := mongo.Connect(options.Client().ApplyURI(cfg.MongoURI))
	if err != nil {
		log.Fatalw("MongoDB", "error", err)
	}
	defer func() { _ = mc.Disconnect(context.Background()) }()
	if err := retry.Do(ctx, retry.Policy{}, func(ctx context.Context) error { return mc.Ping(ctx, nil) }); err != nil {
		log.Fatalw("MongoDB unreachable", "error", err)
	}

	source := osmgt.NewHTTP(cfg.OsmgtURL, cfg.OsmgtToken, cfg.HTTPTimeout)
	rp, err := roleprovider.NewHTTP(cfg.RoleProviderURL, cfg.RoleProviderToken, cfg.HTTPTimeout)
	if err != nil {
		log.Fatalw("role provider", "error", err)
	}
	roles := &roleprovider.Cached{Next: rp, TTL: time.Minute}
	store := &overleaf.Mongo{DB: mc.Database(cfg.MongoDB)}
	runner := &accounts.Runner{Store: store, Access: source, Roles: roles, Log: log}
	var cleanup *accounts.Cleanup
	if cfg.CleanupEnabled() {
		cleanup = &accounts.Cleanup{
			Runner: runner, Projects: store,
			Overleaf: overleaf.NewAPI(cfg.OverleafURL, cfg.CleanupAPIToken, 2*time.Minute),
			Notify:   notify.New(cfg.NotifyURL, cfg.NotifyToken, cfg.HTTPTimeout),
			Policy: accounts.CleanupPolicy{
				DryRun: cfg.CleanupDryRun, InactiveAfter: cfg.CleanupInactiveAfter, DeleteAfter: cfg.CleanupDeleteAfter, NoAccessInactiveAfter: cfg.CleanupNoAccessInactiveAfter, NoAccessDeleteAfter: cfg.CleanupNoAccessDeleteAfter,
				MaxWarnings: cfg.CleanupMaxWarnings, MaxProjectDeletions: cfg.CleanupMaxProjectDeletions, MaxAccountDeletions: cfg.CleanupMaxAccountDeletions,
				ProjectURL: cfg.OverleafPublicURL + "/project", Expire: cfg.CleanupExpire,
			},
		}
	} else {
		log.Warn("NOTIFY_URL not set: no cleanup of inactive projects and accounts")
	}

	// One port for the access hook, /healthz and /metrics (cleanup counters and project counts; Docker network only).
	metrics := accounts.NewMetrics()
	// Project counts (aggregate only) for /metrics, read from Mongo every PROJECT_STATS_INTERVAL and cached, never per scrape.
	metrics.Projects = &accounts.ProjectStats{Store: store, Interval: cfg.ProjectStatsInterval}
	go metrics.Projects.Run(ctx, func(err error) { log.Warnw("project counts not refreshed", "error", err) })
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics)
	if cfg.HookToken != "" {
		h := &hook.Server{
			Token:     cfg.HookToken,
			Decider:   &hook.Decider{Source: source, Roles: roles, MaxAge: cfg.HookAccessMaxAge, MinRefresh: cfg.HookAccessMinRefresh, StaleMax: cfg.HookAccessStaleMax},
			PortalURL: cfg.PortalURL,
			Log:       log,
		}
		if cfg.LLMUserKeyURL != "" {
			// A person's LLM key with the allow at login, against the ID token of the login
			h.Keys = llmkey.NewHTTP(cfg.LLMUserKeyURL, cfg.LLMAppToken, cfg.LLMUserKeyTimeout)
		} else {
			log.Warn("LLM_USER_KEY_URL not set: the access hook hands on no LLM keys")
		}
		mux.Handle("/", h.Handler())
	} else {
		log.Warn("HOOK_TOKEN not set: no access hook")
		mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	}
	go serve(ctx, cfg.HookAddr, mux, log)
	loop.Run(ctx, loop.Schedule{Interval: cfg.Interval}, func(ctx context.Context) error {
		st, err := runner.Full(ctx)
		fields := []any{"users", st.Users, "admins", st.Admins, "access", st.Access, "no_access", st.NoAccess, "unresolved", st.Unresolved}
		if err != nil {
			log.Warnw("full run stopped, next try at the next interval", append(fields, "error", err)...)
			return nil
		}
		log.Infow("full run", fields...)
		if cleanup != nil {
			cst, err := cleanup.Run(ctx)
			metrics.Observe(cst, cfg.CleanupDryRun, err, time.Now())
			cfields := append([]any{"dry_run", cfg.CleanupDryRun}, cst.Fields()...)
			if err != nil {
				log.Warnw("cleanup stopped, next try at the next interval", append(cfields, "error", err)...)
				return nil
			}
			log.Infow("cleanup", cfields...)
		}
		return nil
	}, loop.Options{Name: "full-run", Log: log})
	log.Info("overleaf-sync stopped")
}

// serve runs the access hook until ctx ends.
func serve(ctx context.Context, addr string, h http.Handler, log *zap.SugaredLogger) {
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Infow("listening", "addr", addr, "hook", hook.Path, "metrics", "/metrics")
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalw("access hook", "error", err)
	}
}
