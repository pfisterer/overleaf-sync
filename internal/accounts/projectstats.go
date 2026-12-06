package accounts

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

// ProjectCensusStore reads what the project counts need from Overleaf's database: the projects in the collection projects (ID, Created, LastUpdated, LastOpened; active, archived and trashed alike) and the projects that were deleted since (collection deletedProjects, ID and Created only, also after Overleaf expired them).
type ProjectCensusStore interface {
	ProjectTimes(ctx context.Context) ([]Project, error)
	DeletedProjectTimes(ctx context.Context) ([]Project, error)
}

// ProjectWindows are the windows of the counts, in the order of the metrics: label value and length.
var ProjectWindows = []struct {
	Label string
	D     time.Duration
}{{"1d", 24 * time.Hour}, {"7d", 7 * 24 * time.Hour}, {"30d", 30 * 24 * time.Hour}}

// ProjectCounts are aggregate counts over all projects, no ids, names or people.
type ProjectCounts struct {
	// All is every project in the collection projects (active, archived and trashed; not the deleted ones in deletedProjects).
	All int
	// Active counts per window (1d, 7d, 30d) the projects of All with activity within it, activity as for the cleanup (Project.LastActivity: max of lastUpdated, lastOpened, else creation).
	Active map[string]int
	// Created counts per window the projects created within it (the time in the project's ObjectId; Overleaf keeps no creation field), deleted ones included, each project once.
	Created map[string]int
}

// CountProjects counts live and deleted projects at now.
func CountProjects(live, deleted []Project, now time.Time) ProjectCounts {
	c := ProjectCounts{All: len(live), Active: map[string]int{}, Created: map[string]int{}}
	for _, w := range ProjectWindows {
		c.Active[w.Label], c.Created[w.Label] = 0, 0
	}
	seen := make(map[string]bool, len(live)+len(deleted))
	created := func(p Project) {
		if p.Created.IsZero() || (p.ID != "" && seen[p.ID]) {
			return
		}
		if p.ID != "" {
			seen[p.ID] = true
		}
		for _, w := range ProjectWindows {
			if !p.Created.Before(now.Add(-w.D)) && !p.Created.After(now) {
				c.Created[w.Label]++
			}
		}
	}
	for _, p := range live {
		a := p.LastActivity()
		for _, w := range ProjectWindows {
			if !a.Before(now.Add(-w.D)) {
				c.Active[w.Label]++
			}
		}
		created(p)
	}
	for _, p := range deleted {
		created(p)
	}
	return c
}

// ProjectStats keeps the project counts, refreshed every Interval from Mongo; /metrics only reads the cached counts.
type ProjectStats struct {
	Store    ProjectCensusStore
	Interval time.Duration
	Now      func() time.Time

	mu       sync.Mutex
	counts   ProjectCounts
	at       time.Time
	failures float64
}

// Refresh reads the projects once and replaces the counts; on an error the old counts stay.
func (s *ProjectStats) Refresh(ctx context.Context) error {
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now()
	}
	live, err := s.Store.ProjectTimes(ctx)
	if err == nil {
		var deleted []Project
		if deleted, err = s.Store.DeletedProjectTimes(ctx); err == nil {
			c := CountProjects(live, deleted, now)
			s.mu.Lock()
			s.counts, s.at = c, now
			s.mu.Unlock()
			return nil
		}
	}
	s.mu.Lock()
	s.failures++
	s.mu.Unlock()
	return err
}

// Run refreshes at once and then every Interval until ctx ends; failures are reported to onErr.
func (s *ProjectStats) Run(ctx context.Context, onErr func(error)) {
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := s.Refresh(rctx); err != nil && ctx.Err() == nil && onErr != nil {
			onErr(err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// WriteMetrics writes the cached counts in the Prometheus text format; the gauges appear only after the first successful refresh.
func (s *ProjectStats) WriteMetrics(w io.Writer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintln(w, "# HELP overleaf_projects_refresh_failures_total Refreshes of the project counts from MongoDB that failed (the counts keep their last value).")
	fmt.Fprintln(w, "# TYPE overleaf_projects_refresh_failures_total counter")
	fmt.Fprintf(w, "overleaf_projects_refresh_failures_total %g\n", s.failures)
	if s.at.IsZero() {
		return
	}
	fmt.Fprintln(w, "# HELP overleaf_projects Projects in Overleaf (collection projects: active, archived and trashed count, trashing and archiving are per-person flags; deleted projects in deletedProjects do not). state=all: every project; active_1d/active_7d/active_30d: those opened or changed within the window (latest of lastUpdated and lastOpened, the creation time if neither is set; same activity as the cleanup).")
	fmt.Fprintln(w, "# TYPE overleaf_projects gauge")
	fmt.Fprintf(w, "overleaf_projects{state=\"all\"} %d\n", s.counts.All)
	for _, win := range ProjectWindows {
		fmt.Fprintf(w, "overleaf_projects{state=\"active_%s\"} %d\n", win.Label, s.counts.Active[win.Label])
	}
	fmt.Fprintln(w, "# HELP overleaf_projects_created Projects created within the rolling window before the refresh (creation time = timestamp of the project's ObjectId, Overleaf has no creation field), including those deleted since (deletedProjects), each project once.")
	fmt.Fprintln(w, "# TYPE overleaf_projects_created gauge")
	for _, win := range ProjectWindows {
		fmt.Fprintf(w, "overleaf_projects_created{window=%q} %d\n", win.Label, s.counts.Created[win.Label])
	}
	fmt.Fprintln(w, "# HELP overleaf_projects_refresh_timestamp_seconds When the project counts were last read from MongoDB.")
	fmt.Fprintln(w, "# TYPE overleaf_projects_refresh_timestamp_seconds gauge")
	fmt.Fprintf(w, "overleaf_projects_refresh_timestamp_seconds %d\n", s.at.Unix())
}
