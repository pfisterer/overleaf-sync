package accounts

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeCensus struct {
	live, deleted []Project
	err           error
	calls         int
}

func (f *fakeCensus) ProjectTimes(context.Context) ([]Project, error) {
	f.calls++
	return f.live, f.err
}
func (f *fakeCensus) DeletedProjectTimes(context.Context) ([]Project, error) { return f.deleted, nil }

func census() *fakeCensus {
	return &fakeCensus{
		live: []Project{
			{ID: "a", Created: now.Add(-400 * day)},                                      // untouched since creation long ago
			{ID: "b", Created: now.Add(-400 * day), LastOpened: now.Add(-2 * day)},       // opened 2 days ago
			{ID: "c", Created: now.Add(-100 * day), LastUpdated: now.Add(-20 * day)},     // changed 20 days ago
			{ID: "d", Created: now.Add(-3 * time.Hour)},                                  // created today, never opened
			{ID: "e", Created: now.Add(-10 * day), LastUpdated: now.Add(-40 * day)},      // activity older than creation counts as creation
			{ID: "f", Created: now.Add(-31 * day), LastOpened: now.Add(-12 * time.Hour)}, // opened today
		},
		deleted: []Project{
			{ID: "g", Created: now.Add(-5 * day)},   // created 5 days ago, deleted since
			{ID: "h", Created: now.Add(-200 * day)}, // old, deleted
			{ID: "d", Created: now.Add(-3 * time.Hour)},
		},
	}
}

func TestCountProjects(t *testing.T) {
	f := census()
	c := CountProjects(f.live, f.deleted, now)
	if c.All != 6 {
		t.Errorf("all %d", c.All)
	}
	want := map[string]int{"1d": 2, "7d": 3, "30d": 5}
	for k, v := range want {
		if c.Active[k] != v {
			t.Errorf("active %s: %d, want %d", k, c.Active[k], v)
		}
	}
	// d (today; listed live and deleted, counted once), e (10 days), g (5 days, deleted)
	want = map[string]int{"1d": 1, "7d": 2, "30d": 3}
	for k, v := range want {
		if c.Created[k] != v {
			t.Errorf("created %s: %d, want %d", k, c.Created[k], v)
		}
	}
}

func TestProjectStatsCachesAndKeepsOldCountsOnError(t *testing.T) {
	f := census()
	s := &ProjectStats{Store: f, Interval: time.Minute, Now: func() time.Time { return now }}
	m := NewMetrics()
	m.Projects = s
	scrape := func() string {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		return rec.Body.String()
	}
	if body := scrape(); strings.Contains(body, "overleaf_projects{") {
		t.Fatalf("counts before the first refresh:\n%s", body)
	}
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		scrape()
	}
	if f.calls != 1 {
		t.Fatalf("scrapes hit the store: %d calls", f.calls)
	}
	f.err = errors.New("down")
	if err := s.Refresh(context.Background()); err == nil {
		t.Fatal("no error")
	}
	body := scrape()
	for _, want := range []string{`overleaf_projects{state="all"} 6`, `overleaf_projects{state="active_7d"} 3`, `overleaf_projects{state="active_30d"} 5`, `overleaf_projects_created{window="1d"} 1`, `overleaf_projects_created{window="30d"} 3`, "overleaf_projects_refresh_failures_total 1", "overleaf_projects_refresh_timestamp_seconds 1796385600"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
}

func TestProjectMetricsCarryNoIDs(t *testing.T) {
	s := &ProjectStats{Store: census(), Now: func() time.Time { return now }}
	_ = s.Refresh(context.Background())
	var b bytes.Buffer
	s.WriteMetrics(&b)
	for _, line := range strings.Split(b.String(), "\n") {
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		if !strings.HasPrefix(line, "overleaf_projects") || strings.Contains(line, `"a"`) || strings.Contains(line, `"g"`) {
			t.Errorf("unexpected line %q", line)
		}
	}
}
