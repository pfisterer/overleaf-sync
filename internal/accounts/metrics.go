package accounts

import (
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Metrics are the cleanup's counters in the Prometheus text format (GET /metrics on the hook's port, scraped on the Docker network): what it did since the start (only real actions, never a dry run's), and the counts and outcome of the last pass; with Projects also the cached project counts.
type Metrics struct {
	mu       sync.Mutex
	actions  map[string]float64
	last     CleanupStats
	lastAt   time.Time
	lastOK   bool
	dryRun   bool
	passes   float64
	failures float64
	// Projects adds the project counts (projectstats.go) when set.
	Projects *ProjectStats
}

// NewMetrics returns empty metrics.
func NewMetrics() *Metrics {
	return &Metrics{actions: map[string]float64{"warned": 0, "deleted": 0, "reset": 0, "accounts_deleted": 0}}
}

// Observe records one pass.
func (m *Metrics) Observe(st CleanupStats, dryRun bool, err error, at time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.passes++
	m.last, m.lastAt, m.lastOK, m.dryRun = st, at, err == nil, dryRun
	if err != nil {
		m.failures++
	}
	if !dryRun {
		m.actions["warned"] += float64(st.Warned)
		m.actions["deleted"] += float64(st.Deleted)
		m.actions["reset"] += float64(st.Reset)
		m.actions["accounts_deleted"] += float64(st.AccountsDeleted)
	}
}

func b2f(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	if m.Projects != nil {
		m.Projects.WriteMetrics(w)
	}
	fmt.Fprintln(w, "# HELP overleaf_sync_cleanup_actions_total What the cleanup did since the start (dry runs not counted).")
	fmt.Fprintln(w, "# TYPE overleaf_sync_cleanup_actions_total counter")
	keys := make([]string, 0, len(m.actions))
	for k := range m.actions {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "overleaf_sync_cleanup_actions_total{action=%q} %g\n", k, m.actions[k])
	}
	fmt.Fprintln(w, "# HELP overleaf_sync_cleanup_passes_total Cleanup passes, and those that stopped with an error.")
	fmt.Fprintln(w, "# TYPE overleaf_sync_cleanup_passes_total counter")
	fmt.Fprintf(w, "overleaf_sync_cleanup_passes_total %g\n", m.passes)
	fmt.Fprintln(w, "# TYPE overleaf_sync_cleanup_failed_passes_total counter")
	fmt.Fprintf(w, "overleaf_sync_cleanup_failed_passes_total %g\n", m.failures)
	if m.lastAt.IsZero() {
		return
	}
	fmt.Fprintln(w, "# HELP overleaf_sync_cleanup_last_pass_timestamp_seconds When the last pass ended; _success 1 when it ended without error; dry_run 1 when it only counted.")
	fmt.Fprintln(w, "# TYPE overleaf_sync_cleanup_last_pass_timestamp_seconds gauge")
	fmt.Fprintf(w, "overleaf_sync_cleanup_last_pass_timestamp_seconds %d\n", m.lastAt.Unix())
	fmt.Fprintln(w, "# TYPE overleaf_sync_cleanup_last_pass_success gauge")
	fmt.Fprintf(w, "overleaf_sync_cleanup_last_pass_success %d\n", b2f(m.lastOK))
	fmt.Fprintln(w, "# TYPE overleaf_sync_cleanup_dry_run gauge")
	fmt.Fprintf(w, "overleaf_sync_cleanup_dry_run %d\n", b2f(m.dryRun))
	fmt.Fprintln(w, "# HELP overleaf_sync_cleanup_last_pass The counts of the last pass (in a dry run: what would have happened).")
	fmt.Fprintln(w, "# TYPE overleaf_sync_cleanup_last_pass gauge")
	f := m.last.Fields()
	for i := 0; i+1 < len(f); i += 2 {
		v := f[i+1]
		if b, ok := v.(bool); ok {
			v = b2f(b)
		}
		fmt.Fprintf(w, "overleaf_sync_cleanup_last_pass{count=%q} %v\n", f[i], v)
	}
}
