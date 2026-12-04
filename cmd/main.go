// Command overleaf-sync keeps the accounts of an Overleaf instance in line with the LaTeX projects of the cloud self-service portal: who is a member of an active LaTeX project may use Overleaf, with the compile time and AI assistant of their projects; everybody else (except Overleaf admins) is suspended.
package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/logging"
	"github.com/pfisterer/cloud-self-service-golib/loop"
	"github.com/pfisterer/cloud-self-service-golib/retry"
	"github.com/pfisterer/overleaf-sync/internal/config"
	"github.com/pfisterer/overleaf-sync/internal/overleaf"
	"github.com/pfisterer/overleaf-sync/internal/projects"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"github.com/pfisterer/overleaf-sync/internal/syncer"
	"github.com/redis/go-redis/v9"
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
	rc := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword})
	defer func() { _ = rc.Close() }()
	if err := retry.Do(ctx, retry.Policy{}, func(ctx context.Context) error { return rc.Ping(ctx).Err() }); err != nil {
		log.Fatalw("Redis unreachable", "error", err)
	}

	var source projects.Source = projects.NewHTTP(cfg.OsmgtURL, cfg.OsmgtToken, cfg.HTTPTimeout)
	if cfg.ProjectsFile != "" {
		source = projects.File{Path: cfg.ProjectsFile}
	}
	rp, err := roleprovider.NewHTTP(cfg.RoleProviderURL, cfg.RoleProviderToken, cfg.HTTPTimeout)
	if err != nil {
		log.Fatalw("role provider", "error", err)
	}
	store := &overleaf.Mongo{DB: mc.Database(cfg.MongoDB)}
	s := &syncer.Syncer{
		Store:          store,
		Sessions:       &overleaf.Sessions{Client: rc, IndividualChannels: cfg.PublishOnIndividualChannels},
		Projects:       source,
		Roles:          &roleprovider.Cached{Next: rp, TTL: time.Minute},
		Log:            log,
		DryRun:         cfg.DryRun,
		Guard:          syncer.Guard{Fraction: cfg.GuardFraction, Min: cfg.GuardMin},
		ProjectsMaxAge: time.Minute,
	}

	if cfg.Watch {
		go watch(ctx, store, s, log)
	}
	loop.Run(ctx, loop.Schedule{Interval: cfg.Interval}, func(ctx context.Context) error {
		st, err := s.Full(ctx)
		fields := []any{"dry_run", st.DryRun, "projects", st.Projects, "users", st.Users, "admins", st.Admins, "eligible", st.Eligible, "access", st.Access, "no_access", st.NoAccess, "unresolved", st.Unresolved, "unchanged", st.Unchanged, "set_compile_timeout", st.CompileTimeout, "set_ai", st.AI, "suspend", st.Suspend, "unsuspend", st.Unsuspend, "failed", st.Failed, "sessions_closed", st.SessionsClosed}
		switch {
		case errors.Is(err, syncer.ErrMassSuspension):
			return nil // logged as an alarm by the run itself
		case err != nil:
			log.Warnw("full run: nothing changed, next try at the next interval", append(fields, "error", err)...)
			return nil
		}
		log.Infow("full run", fields...)
		return nil
	}, loop.Options{Name: "full-sync", Log: log})
	log.Info("overleaf-sync stopped")
}

// watch follows the change stream and restarts it after an error; what happens while it is down is covered by the next full run.
func watch(ctx context.Context, store *overleaf.Mongo, s *syncer.Syncer, log *zap.SugaredLogger) {
	for ctx.Err() == nil {
		err := store.Watch(ctx, func(id string) {
			if err := s.One(ctx, id); err != nil {
				log.Warnw("account from the change stream left as it is", "user", id, "error", err)
			}
		})
		if ctx.Err() != nil {
			return
		}
		log.Warnw("change stream ended, restarting", "error", err)
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
}
