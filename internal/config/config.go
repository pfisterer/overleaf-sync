// Package config reads the service's configuration from the environment (and a .env file in development).
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
	"github.com/pfisterer/cloud-self-service-golib/envconf"
	"github.com/pfisterer/cloud-self-service-golib/redact"
)

// Config is everything the service is told.
type Config struct {
	DevMode bool
	// MongoURI is Overleaf's database (MONGO_URI); it must reach the replica set's primary, change streams need one. MongoDB is the database of the URI path, default sharelatex (MONGO_DB).
	MongoURI string
	MongoDB  string
	// RedisAddr and RedisPassword are Overleaf's Redis, where its sessions live (REDIS_ADDR, REDIS_PASSWORD).
	RedisAddr     string
	RedisPassword string
	// PublishOnIndividualChannels mirrors Overleaf's setting of the same name (PUBLISH_ON_INDIVIDUAL_CHANNELS).
	PublishOnIndividualChannels bool
	// OsmgtURL and OsmgtToken read the LaTeX projects from openstack-management-api (OSMGT_URL, OSMGT_TOKEN). ProjectsFile instead reads them from a file in the same format (PROJECTS_FILE), for a dry run without os-mgt-api; it wins when set.
	OsmgtURL     string
	OsmgtToken   string
	ProjectsFile string
	// RoleProviderURL and RoleProviderToken resolve a person's groups (ROLE_PROVIDER_URL, ROLE_PROVIDER_TOKEN: a resolve token).
	RoleProviderURL   string
	RoleProviderToken string
	// Interval is the time between two full runs (SYNC_INTERVAL, a Go duration, default 15m).
	Interval time.Duration
	// HTTPTimeout bounds every call of os-mgt-api and the role provider (HTTP_TIMEOUT, default 10s).
	HTTPTimeout time.Duration
	// DryRun only counts and logs what would change (DRY_RUN, default true: switching on is a decision, not a default).
	DryRun bool
	// Watch follows the change stream of users between full runs (WATCH, default true).
	Watch bool
	// GuardFraction and GuardMin: a full run that would suspend more than GuardFraction of the active non-admin accounts and more than GuardMin of them changes nothing (MASS_GUARD_FRACTION, default 0.5; MASS_GUARD_MIN, default 2).
	GuardFraction float64
	GuardMin      int
}

// Load reads the configuration and checks it.
func Load() (Config, error) {
	if _, err := os.Stat(".env"); err == nil {
		if err := godotenv.Overload(".env"); err != nil {
			return Config{}, fmt.Errorf("failed to load .env: %w", err)
		}
	}
	c := Config{
		DevMode:                     envconf.String("API_MODE", "production") == "development",
		MongoURI:                    envconf.String("MONGO_URI", "mongodb://mongo:27017/?directConnection=true"),
		MongoDB:                     envconf.String("MONGO_DB", "sharelatex"),
		RedisAddr:                   envconf.String("REDIS_ADDR", "redis:6379"),
		RedisPassword:               envconf.String("REDIS_PASSWORD", ""),
		PublishOnIndividualChannels: envconf.Bool("PUBLISH_ON_INDIVIDUAL_CHANNELS", false),
		OsmgtURL:                    envconf.String("OSMGT_URL", ""),
		OsmgtToken:                  envconf.String("OSMGT_TOKEN", ""),
		ProjectsFile:                envconf.String("PROJECTS_FILE", ""),
		RoleProviderURL:             envconf.String("ROLE_PROVIDER_URL", ""),
		RoleProviderToken:           envconf.String("ROLE_PROVIDER_TOKEN", ""),
		DryRun:                      envconf.Bool("DRY_RUN", true),
		Watch:                       envconf.Bool("WATCH", true),
		GuardMin:                    envconf.Int("MASS_GUARD_MIN", 2),
	}
	var err error
	if c.Interval, err = duration("SYNC_INTERVAL", 15*time.Minute); err != nil {
		return c, err
	}
	if c.HTTPTimeout, err = duration("HTTP_TIMEOUT", 10*time.Second); err != nil {
		return c, err
	}
	if c.GuardFraction, err = strconv.ParseFloat(envconf.String("MASS_GUARD_FRACTION", "0.5"), 64); err != nil {
		return c, fmt.Errorf("MASS_GUARD_FRACTION: %w", err)
	}
	return c, c.validate()
}

func duration(key string, def time.Duration) (time.Duration, error) {
	v := envconf.String(key, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

func (c Config) validate() error {
	var errs []error
	if c.ProjectsFile == "" && (c.OsmgtURL == "" || c.OsmgtToken == "") {
		errs = append(errs, errors.New("OSMGT_URL and OSMGT_TOKEN (or PROJECTS_FILE) are required"))
	}
	if c.RoleProviderURL == "" || c.RoleProviderToken == "" {
		errs = append(errs, errors.New("ROLE_PROVIDER_URL and ROLE_PROVIDER_TOKEN are required"))
	}
	if c.Interval < time.Minute {
		errs = append(errs, errors.New("SYNC_INTERVAL must be at least 1m"))
	}
	if c.GuardFraction <= 0 || c.GuardFraction > 1 {
		errs = append(errs, errors.New("MASS_GUARD_FRACTION must be in (0, 1]"))
	}
	if c.GuardMin < 0 {
		errs = append(errs, errors.New("MASS_GUARD_MIN must not be negative"))
	}
	return errors.Join(errs...)
}

// LogFields is the configuration as a startup log line may show it: no secret, no password of a URI.
func (c Config) LogFields() []any {
	return []any{
		"mongo_uri", redact.ConnString(c.MongoURI), "mongo_db", c.MongoDB, "redis_addr", c.RedisAddr, "redis_password", redact.Secret(c.RedisPassword),
		"osmgt_url", c.OsmgtURL, "osmgt_token", redact.Secret(c.OsmgtToken), "projects_file", c.ProjectsFile,
		"role_provider_url", c.RoleProviderURL, "role_provider_token", redact.Secret(c.RoleProviderToken),
		"interval", c.Interval.String(), "http_timeout", c.HTTPTimeout.String(), "dry_run", c.DryRun, "watch", c.Watch,
		"mass_guard_fraction", c.GuardFraction, "mass_guard_min", c.GuardMin, "publish_on_individual_channels", c.PublishOnIndividualChannels,
	}
}
