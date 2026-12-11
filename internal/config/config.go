// Package config reads the service's configuration from the environment (and a .env file in development).
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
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
	// ProjectStatsInterval is the time between two readings of the project counts for /metrics (PROJECT_STATS_INTERVAL, default 5m).
	ProjectStatsInterval time.Duration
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
	// LLMUserKeyURL and LLMAppToken fetch a person's LLM key at login for the allow (LLM_USER_KEY_URL, llm-management-api's POST /v1/apps/overleaf/user-key; LLM_APP_TOKEN, Overleaf's app token there), handing on the ID token Overleaf got at the login; both or neither, without them the answers carry no key. LLMUserKeyTimeout bounds that call (LLM_USER_KEY_TIMEOUT, default 5s; Overleaf's ACCESS_HOOK_TIMEOUT_MS must leave room for it).
	LLMUserKeyURL     string
	LLMAppToken       string
	LLMUserKeyTimeout time.Duration

	// The cleanup of inactive projects and accounts, after each full run; off without NOTIFY_URL.
	// NotifyURL and NotifyToken reach the notification service (NOTIFY_URL, its base URL; NOTIFY_TOKEN, this service's sender token there).
	NotifyURL   string
	NotifyToken string
	// OverleafURL is Overleaf on the Docker network (OVERLEAF_URL, default http://sharelatex:3000: the API process, which serves the private API router with /internal/; nginx on port 80 only reaches the web process) with the fork's cleanup API and its token (CLEANUP_API_TOKEN); OverleafPublicURL is where people open a project (OVERLEAF_PUBLIC_URL, default https://sharelatex.services.dhbw.cloud).
	OverleafURL       string
	CleanupAPIToken   string
	OverleafPublicURL string
	// CleanupDryRun only counts (CLEANUP_DRY_RUN, default true; only "false" or another false value of strconv.ParseBool switches it off).
	CleanupDryRun bool
	// CleanupInactiveAfter is the time without activity before the warning, CleanupDeleteAfter the time after it before the deletion (CLEANUP_INACTIVE_AFTER, CLEANUP_DELETE_AFTER: a Go duration or a number of days such as 90d; default 90d each).
	CleanupInactiveAfter time.Duration
	CleanupDeleteAfter   time.Duration
	// CleanupNoAccessInactiveAfter / CleanupNoAccessDeleteAfter are the shorter periods for projects whose owner has no access any more (CLEANUP_NO_ACCESS_INACTIVE_AFTER, CLEANUP_NO_ACCESS_DELETE_AFTER, default 30d each; 0 = the normal periods).
	CleanupNoAccessInactiveAfter time.Duration
	CleanupNoAccessDeleteAfter   time.Duration
	// Caps per pass (CLEANUP_MAX_WARNINGS 100, CLEANUP_MAX_PROJECT_DELETIONS 20, CLEANUP_MAX_ACCOUNT_DELETIONS 20).
	CleanupMaxWarnings         int
	CleanupMaxProjectDeletions int
	CleanupMaxAccountDeletions int
	// CleanupExpire lets Overleaf expire deleted projects and accounts after their restore time (CLEANUP_EXPIRE, default true; the time is Overleaf's OVERLEAF_PROJECT_HARD_DELETION_DELAY and OVERLEAF_USER_HARD_DELETION_DELAY).
	CleanupExpire bool
}

// CleanupEnabled says whether the cleanup runs at all.
func (c Config) CleanupEnabled() bool { return c.NotifyURL != "" }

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
		LLMUserKeyURL:     envconf.String("LLM_USER_KEY_URL", ""),
		LLMAppToken:       envconf.String("LLM_APP_TOKEN", ""),

		NotifyURL:                  envconf.String("NOTIFY_URL", ""),
		NotifyToken:                envconf.String("NOTIFY_TOKEN", ""),
		OverleafURL:                envconf.String("OVERLEAF_URL", "http://sharelatex:3000"),
		CleanupAPIToken:            envconf.String("CLEANUP_API_TOKEN", ""),
		OverleafPublicURL:          envconf.String("OVERLEAF_PUBLIC_URL", "https://sharelatex.services.dhbw.cloud"),
		CleanupDryRun:              envconf.Bool("CLEANUP_DRY_RUN", true),
		CleanupMaxWarnings:         envconf.Int("CLEANUP_MAX_WARNINGS", 100),
		CleanupMaxProjectDeletions: envconf.Int("CLEANUP_MAX_PROJECT_DELETIONS", 20),
		CleanupMaxAccountDeletions: envconf.Int("CLEANUP_MAX_ACCOUNT_DELETIONS", 20),
		CleanupExpire:              envconf.Bool("CLEANUP_EXPIRE", true),
	}
	var err error
	if c.Interval, err = duration("SYNC_INTERVAL", 15*time.Minute); err != nil {
		return c, err
	}
	if c.ProjectStatsInterval, err = duration("PROJECT_STATS_INTERVAL", 5*time.Minute); err != nil {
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
	if c.LLMUserKeyTimeout, err = duration("LLM_USER_KEY_TIMEOUT", 5*time.Second); err != nil {
		return c, err
	}
	if c.CleanupInactiveAfter, err = duration("CLEANUP_INACTIVE_AFTER", 90*24*time.Hour); err != nil {
		return c, err
	}
	if c.CleanupDeleteAfter, err = duration("CLEANUP_DELETE_AFTER", 90*24*time.Hour); err != nil {
		return c, err
	}
	if c.CleanupNoAccessInactiveAfter, err = duration("CLEANUP_NO_ACCESS_INACTIVE_AFTER", 30*24*time.Hour); err != nil {
		return c, err
	}
	if c.CleanupNoAccessDeleteAfter, err = duration("CLEANUP_NO_ACCESS_DELETE_AFTER", 30*24*time.Hour); err != nil {
		return c, err
	}
	return c, c.validate()
}

func duration(key string, def time.Duration) (time.Duration, error) {
	v := envconf.String(key, "")
	if v == "" {
		return def, nil
	}
	// Days as well, since Go durations stop at hours: 90d.
	if days, ok := strings.CutSuffix(v, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%s: %q is not a number of days", key, v)
		}
		return time.Duration(n) * 24 * time.Hour, nil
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
	if c.ProjectStatsInterval < time.Minute {
		errs = append(errs, errors.New("PROJECT_STATS_INTERVAL must be at least 1m"))
	}
	if c.HookToken != "" && len(c.HookToken) < 16 {
		errs = append(errs, errors.New("HOOK_TOKEN must be at least 16 characters"))
	}
	if (c.LLMUserKeyURL == "") != (c.LLMAppToken == "") {
		errs = append(errs, errors.New("LLM_USER_KEY_URL and LLM_APP_TOKEN go together"))
	}
	if c.LLMAppToken != "" && len(c.LLMAppToken) < 32 {
		errs = append(errs, errors.New("LLM_APP_TOKEN must be at least 32 characters"))
	}
	if c.LLMUserKeyURL != "" && c.LLMUserKeyTimeout <= 0 {
		errs = append(errs, errors.New("LLM_USER_KEY_TIMEOUT must be above 0"))
	}
	if c.CleanupEnabled() {
		if !c.CleanupDryRun && (c.NotifyToken == "" || len(c.CleanupAPIToken) < 32) {
			errs = append(errs, errors.New("the cleanup without CLEANUP_DRY_RUN needs NOTIFY_TOKEN and CLEANUP_API_TOKEN (at least 32 characters)"))
		}
		if c.CleanupInactiveAfter < time.Minute || c.CleanupDeleteAfter < time.Minute {
			errs = append(errs, errors.New("CLEANUP_INACTIVE_AFTER and CLEANUP_DELETE_AFTER must be at least 1m"))
		}
		if c.CleanupMaxWarnings < 0 || c.CleanupMaxProjectDeletions < 0 || c.CleanupMaxAccountDeletions < 0 {
			errs = append(errs, errors.New("CLEANUP_MAX_* must not be negative"))
		}
	}
	return errors.Join(errs...)
}

// LogFields is the configuration as a startup log line may show it: no secret, no password of a URI.
func (c Config) LogFields() []any {
	return []any{
		"mongo_uri", redact.ConnString(c.MongoURI), "mongo_db", c.MongoDB,
		"osmgt_url", c.OsmgtURL, "osmgt_token", redact.Secret(c.OsmgtToken),
		"role_provider_url", c.RoleProviderURL, "role_provider_token", redact.Secret(c.RoleProviderToken),
		"interval", c.Interval.String(), "project_stats_interval", c.ProjectStatsInterval.String(), "http_timeout", c.HTTPTimeout.String(),
		"hook_addr", c.HookAddr, "hook_token", redact.Secret(c.HookToken), "hook_access_max_age", c.HookAccessMaxAge.String(), "portal_url", c.PortalURL,
		"llm_user_key_url", c.LLMUserKeyURL, "llm_app_token", redact.Secret(c.LLMAppToken), "llm_user_key_timeout", c.LLMUserKeyTimeout.String(),
		"cleanup", c.CleanupEnabled(), "cleanup_dry_run", c.CleanupDryRun, "notify_url", c.NotifyURL, "notify_token", redact.Secret(c.NotifyToken),
		"overleaf_url", c.OverleafURL, "cleanup_api_token", redact.Secret(c.CleanupAPIToken), "overleaf_public_url", c.OverleafPublicURL,
		"cleanup_inactive_after", c.CleanupInactiveAfter.String(), "cleanup_delete_after", c.CleanupDeleteAfter.String(), "cleanup_no_access_inactive_after", c.CleanupNoAccessInactiveAfter.String(), "cleanup_no_access_delete_after", c.CleanupNoAccessDeleteAfter.String(),
		"cleanup_max_warnings", c.CleanupMaxWarnings, "cleanup_max_project_deletions", c.CleanupMaxProjectDeletions, "cleanup_max_account_deletions", c.CleanupMaxAccountDeletions, "cleanup_expire", c.CleanupExpire,
	}
}
