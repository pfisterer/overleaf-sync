// Package config reads the service's configuration from the environment (and a .env file in development).
package config

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/joho/godotenv"
	"github.com/pfisterer/cloud-self-service-golib/envconf"
	"github.com/pfisterer/cloud-self-service-golib/redact"
)

// Config is everything the service is told.
type Config struct {
	DevMode bool
	// MongoURI is Overleaf's database (MONGO_URI), only read. MongoDB is the database, default sharelatex (MONGO_DB).
	MongoURI string
	MongoDB  string
	// OsmgtURL and OsmgtToken ask openstack-management-api what a person may do in Overleaf (OSMGT_URL, OSMGT_TOKEN: a service read token; GET /v1/areas/latex/access).
	OsmgtURL   string
	OsmgtToken string
	// RoleProviderURL and RoleProviderToken resolve a person's groups (ROLE_PROVIDER_URL, ROLE_PROVIDER_TOKEN: a resolve token).
	RoleProviderURL   string
	RoleProviderToken string
	// Interval is the time between two full runs (SYNC_INTERVAL, a Go duration, default 15m).
	Interval time.Duration
	// HTTPTimeout bounds every call of os-mgt-api and the role provider (HTTP_TIMEOUT, default 10s).
	HTTPTimeout time.Duration
	// HookAddr is where the access hook listens (HOOK_ADDR, default :8080); HookToken is the Bearer token Overleaf sends (HOOK_TOKEN); without it the hook is off.
	HookAddr  string
	HookToken string
	// HookAccessMaxAge is how long the hook keeps a person's allow (HOOK_ACCESS_MAX_AGE, default 3m); a deny is kept only HOOK_ACCESS_MIN_REFRESH (default 15s), which also bounds how often a failing source is asked for the same person. When os-mgt-api or the role provider fails, an answer younger than HOOK_ACCESS_STALE_MAX (default 15m) still holds.
	HookAccessMaxAge     time.Duration
	HookAccessMinRefresh time.Duration
	HookAccessStaleMax   time.Duration
	// PortalURL is where a deny sends the person (PORTAL_URL, default https://self-service.dhbw.cloud).
	PortalURL string
}

// Load reads the configuration and checks it.
func Load() (Config, error) {
	if _, err := os.Stat(".env"); err == nil {
		if err := godotenv.Overload(".env"); err != nil {
			return Config{}, fmt.Errorf("failed to load .env: %w", err)
		}
	}
	c := Config{
		DevMode:           envconf.String("API_MODE", "production") == "development",
		MongoURI:          envconf.String("MONGO_URI", "mongodb://mongo:27017/?directConnection=true"),
		MongoDB:           envconf.String("MONGO_DB", "sharelatex"),
		OsmgtURL:          envconf.String("OSMGT_URL", ""),
		OsmgtToken:        envconf.String("OSMGT_TOKEN", ""),
		RoleProviderURL:   envconf.String("ROLE_PROVIDER_URL", ""),
		RoleProviderToken: envconf.String("ROLE_PROVIDER_TOKEN", ""),
		HookAddr:          envconf.String("HOOK_ADDR", ":8080"),
		HookToken:         envconf.String("HOOK_TOKEN", ""),
		PortalURL:         envconf.String("PORTAL_URL", "https://self-service.dhbw.cloud"),
	}
	var err error
	if c.Interval, err = duration("SYNC_INTERVAL", 15*time.Minute); err != nil {
		return c, err
	}
	if c.HTTPTimeout, err = duration("HTTP_TIMEOUT", 10*time.Second); err != nil {
		return c, err
	}
	if c.HookAccessMaxAge, err = duration("HOOK_ACCESS_MAX_AGE", 3*time.Minute); err != nil {
		return c, err
	}
	if c.HookAccessMinRefresh, err = duration("HOOK_ACCESS_MIN_REFRESH", 15*time.Second); err != nil {
		return c, err
	}
	if c.HookAccessStaleMax, err = duration("HOOK_ACCESS_STALE_MAX", 15*time.Minute); err != nil {
		return c, err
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
	if c.OsmgtURL == "" || c.OsmgtToken == "" {
		errs = append(errs, errors.New("OSMGT_URL and OSMGT_TOKEN are required"))
	}
	if c.RoleProviderURL == "" || c.RoleProviderToken == "" {
		errs = append(errs, errors.New("ROLE_PROVIDER_URL and ROLE_PROVIDER_TOKEN are required"))
	}
	if c.Interval < time.Minute {
		errs = append(errs, errors.New("SYNC_INTERVAL must be at least 1m"))
	}
	if c.HookToken != "" && len(c.HookToken) < 16 {
		errs = append(errs, errors.New("HOOK_TOKEN must be at least 16 characters"))
	}
	return errors.Join(errs...)
}

// LogFields is the configuration as a startup log line may show it: no secret, no password of a URI.
func (c Config) LogFields() []any {
	return []any{
		"mongo_uri", redact.ConnString(c.MongoURI), "mongo_db", c.MongoDB,
		"osmgt_url", c.OsmgtURL, "osmgt_token", redact.Secret(c.OsmgtToken),
		"role_provider_url", c.RoleProviderURL, "role_provider_token", redact.Secret(c.RoleProviderToken),
		"interval", c.Interval.String(), "http_timeout", c.HTTPTimeout.String(),
		"hook_addr", c.HookAddr, "hook_token", redact.Secret(c.HookToken), "hook_access_max_age", c.HookAccessMaxAge.String(), "portal_url", c.PortalURL,
	}
}
