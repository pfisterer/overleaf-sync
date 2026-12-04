// Command overleaf-sync connects an Overleaf instance to what the cloud self-service portal grants in LaTeX: os-mgt-api answers per person (root admins, and whoever an auto-approve budget grants LaTeX at once), with the compile time, AI assistant and storage of their most generous budget. Overleaf asks its access hook (HOOK_TOKEN) at login and while a person is active; the answer carries the person's settings, which Overleaf writes to the account itself. A full run over the accounts at start and every SYNC_INTERVAL only reads and counts; further jobs over the accounts (such as a cleanup of long inactive ones) belong there as further runs (package accounts).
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
	runner := &accounts.Runner{Store: &overleaf.Mongo{DB: mc.Database(cfg.MongoDB)}, Access: source, Roles: roles, Log: log}

	if cfg.HookToken != "" {
		h := &hook.Server{
			Token:     cfg.HookToken,
			Decider:   &hook.Decider{Source: source, Roles: roles, MaxAge: cfg.HookAccessMaxAge, MinRefresh: cfg.HookAccessMinRefresh, StaleMax: cfg.HookAccessStaleMax},
			PortalURL: cfg.PortalURL,
			Log:       log,
		}
		go serve(ctx, cfg.HookAddr, h.Handler(), log)
	} else {
		log.Warn("HOOK_TOKEN not set: no access hook")
	}
	loop.Run(ctx, loop.Schedule{Interval: cfg.Interval}, func(ctx context.Context) error {
		st, err := runner.Full(ctx)
		fields := []any{"users", st.Users, "admins", st.Admins, "access", st.Access, "no_access", st.NoAccess, "unresolved", st.Unresolved}
		if err != nil {
			log.Warnw("full run stopped, next try at the next interval", append(fields, "error", err)...)
			return nil
		}
		log.Infow("full run", fields...)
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
	log.Infow("access hook listening", "addr", addr, "path", hook.Path)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalw("access hook", "error", err)
	}
}
