package accounts

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/notify"
	"github.com/pfisterer/overleaf-sync/internal/osmgt"
	"github.com/pfisterer/overleaf-sync/internal/overleaf/result"
	"go.uber.org/zap"
)

const day = 24 * time.Hour

var now = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

type fakeProjects struct {
	pingErr  error
	projects []Project
	owned    map[string]int
	records  []Record
}

func (f *fakeProjects) Ping(context.Context) error { return f.pingErr }
func (f *fakeProjects) Projects(context.Context) ([]Project, error) {
	return append([]Project(nil), f.projects...), nil
}
func (f *fakeProjects) OwnedProjects(context.Context) (map[string]int, error) {
	if f.owned != nil {
		return f.owned, nil
	}
	m := map[string]int{}
	for _, p := range f.projects {
		m[p.OwnerID]++
	}
	return m, nil
}
func (f *fakeProjects) find(id string) *Project {
	for i := range f.projects {
		if f.projects[i].ID == id {
			return &f.projects[i]
		}
	}
	return nil
}
func (f *fakeProjects) SetMark(_ context.Context, id string, m Mark) (bool, error) {
	p := f.find(id)
	if p == nil || p.Mark != nil || p.LastActivity().After(m.Activity) {
		return false, nil
	}
	p.Mark = &m
	return true, nil
}
func (f *fakeProjects) ClearMark(_ context.Context, id string) error {
	if p := f.find(id); p != nil {
		p.Mark = nil
	}
	return nil
}
func (f *fakeProjects) Record(_ context.Context, r Record) error {
	f.records = append(f.records, r)
	return nil
}

type fakeNotify struct {
	healthErr error
	outcome   string
	sendErr   error
	events    []notify.Event
}

func (f *fakeNotify) Healthy(context.Context) error { return f.healthErr }
func (f *fakeNotify) Send(_ context.Context, ev notify.Event) (string, error) {
	f.events = append(f.events, ev)
	if f.sendErr != nil {
		return "", f.sendErr
	}
	if ev.Resolve {
		return notify.Resolved, nil
	}
	if f.outcome != "" {
		return f.outcome, nil
	}
	return notify.Accepted, nil
}

type fakeOverleaf struct {
	store         *fakeProjects
	deleted       []string
	usersDeleted  []string
	expired       int
	answerProject string
}

func (f *fakeOverleaf) DeleteProject(_ context.Context, id string, act time.Time) (string, error) {
	if f.answerProject != "" {
		return f.answerProject, nil
	}
	p := f.store.find(id)
	if p == nil {
		return result.NotFound, nil
	}
	if p.LastActivity().After(act) {
		return result.Active, nil
	}
	f.deleted = append(f.deleted, id)
	var rest []Project
	for _, q := range f.store.projects {
		if q.ID != id {
			rest = append(rest, q)
		}
	}
	f.store.projects = rest
	return result.Deleted, nil
}
func (f *fakeOverleaf) DeleteUser(_ context.Context, id string) (string, error) {
	f.usersDeleted = append(f.usersDeleted, id)
	return result.Deleted, nil
}
func (f *fakeOverleaf) Expire(context.Context) error { f.expired++; return nil }

type env struct {
	c   *Cleanup
	ps  *fakeProjects
	n   *fakeNotify
	ol  *fakeOverleaf
	now time.Time
}

// users: u1 owns p1 (b@x.de, access through group kurs), u2 collaborates (c@x.de, no access), admin has no projects.
func newEnv(t *testing.T, src osmgt.Source, projects ...Project) *env {
	t.Helper()
	e := &env{ps: &fakeProjects{projects: projects}, n: &fakeNotify{}, now: now}
	e.ol = &fakeOverleaf{store: e.ps}
	users := store{users: []User{{ID: "u1", Email: "b@x.de"}, {ID: "u2", Email: "c@x.de"}, {ID: "adm", Email: "admin@x.de", IsAdmin: true}}}
	if src == nil {
		src = osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:kurs"}}, {Tokens: []string{"user:c@x.de"}}}}
	}
	r := &Runner{Store: users, Access: src, Roles: roles{"b@x.de": {"group:kurs#member"}}, Log: zap.NewNop().Sugar()}
	e.c = &Cleanup{Runner: r, Projects: e.ps, Overleaf: e.ol, Notify: e.n, Now: func() time.Time { return e.now },
		Policy: CleanupPolicy{InactiveAfter: 90 * day, DeleteAfter: 90 * day, MaxWarnings: 100, MaxProjectDeletions: 20, MaxAccountDeletions: 20, ProjectURL: "https://sharelatex.example/project", Expire: true}}
	return e
}

func (e *env) run(t *testing.T) CleanupStats {
	t.Helper()
	st, err := e.c.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v (%+v)", err, st)
	}
	return st
}

func project(id string, lastActivity time.Time) Project {
	return Project{ID: id, Name: "Thesis " + id, OwnerID: "u1", Writers: []string{"u2", "gone"}, Created: lastActivity.Add(-day), LastUpdated: lastActivity}
}

func TestLastActivityIsTheLatestOfUpdatedOpenedCreated(t *testing.T) {
	p := Project{Created: now.Add(-10 * day), LastUpdated: now.Add(-5 * day), LastOpened: now.Add(-2 * day)}
	if !p.LastActivity().Equal(now.Add(-2 * day)) {
		t.Fatal(p.LastActivity())
	}
	if !(Project{Created: now}).LastActivity().Equal(now) {
		t.Fatal("never touched: creation")
	}
}

func TestWarnOnceThenDeleteAfterTheSecondPeriod(t *testing.T) {
	e := newEnv(t, nil, project("p1", now.Add(-91*day)), project("p2", now.Add(-89*day)))
	st := e.run(t)
	if st.Warned != 1 || st.Inactive != 1 || len(e.n.events) != 1 {
		t.Fatalf("%+v %d events", st, len(e.n.events))
	}
	ev := e.n.events[0]
	if ev.Type != notify.TypeDeletionPending || ev.Class != "action" || ev.Object.URL != "https://sharelatex.example/project/p1" || len(ev.Recipients) != 2 || ev.Recipients[0].User != "b@x.de" || ev.Recipients[1].User != "c@x.de" {
		t.Fatalf("event %+v", ev)
	}
	if ev.Due == nil || !ev.Due.Equal(now.Add(90*day)) || ev.Data["delete_at"] == nil || ev.Data["inactive_months"] != 3 || ev.Data["owner_no_access"] != nil {
		t.Fatalf("due/data %+v %+v", ev.Due, ev.Data)
	}
	mk := e.ps.find("p1").Mark
	if mk == nil || mk.Notify != notify.Accepted || !mk.DueAt.Equal(now.Add(90*day)) {
		t.Fatalf("mark %+v", mk)
	}
	// Exactly one warning for p1: further passes send nothing about it (p2 gets its own once it is inactive long enough).
	e.now = now.Add(30 * day)
	e.run(t)
	for _, ev := range e.n.events[1:] {
		if ev.Object != nil && ev.Object.ID == "p1" {
			t.Fatalf("second warning for p1: %+v", ev)
		}
	}
	// Due: deleted through Overleaf and recorded.
	e.now = now.Add(90 * day)
	st = e.run(t)
	if st.Deleted != 1 || len(e.ol.deleted) != 1 || e.ol.deleted[0] != "p1" || len(e.ps.records) != 1 || e.ps.records[0].Kind != "project" || e.ps.records[0].Notify != notify.Accepted {
		t.Fatalf("%+v deleted %v records %+v", st, e.ol.deleted, e.ps.records)
	}
	if e.ol.expired == 0 {
		t.Error("no expiry")
	}
}

func TestActivityResetsEverything(t *testing.T) {
	e := newEnv(t, nil, project("p1", now.Add(-91*day)))
	e.run(t)
	key := e.n.events[0].Key
	// Somebody opens it a month later.
	e.ps.projects[0].LastOpened = now.Add(30 * day)
	e.now = now.Add(31 * day)
	st := e.run(t)
	if st.Reset != 1 || e.ps.find("p1").Mark != nil {
		t.Fatalf("%+v", st)
	}
	if last := e.n.events[len(e.n.events)-1]; !last.Resolve || last.Key != key {
		t.Fatalf("no resolve of the old warning: %+v", last)
	}
	// No deletion when the old due date comes.
	e.now = now.Add(91 * day)
	if st := e.run(t); st.Deleted != 0 || len(e.ol.deleted) != 0 {
		t.Fatalf("%+v", st)
	}
	// A new warning after the next three inactive months, under a new key.
	e.now = now.Add(30*day + 91*day)
	e.run(t)
	last := e.n.events[len(e.n.events)-1]
	if last.Resolve || last.Key == key {
		t.Fatalf("no new warning: %+v", last)
	}
}

func TestActivityRightBeforeDeletionKeepsTheProject(t *testing.T) {
	e := newEnv(t, nil, project("p1", now.Add(-91*day)))
	e.run(t)
	e.now = now.Add(90 * day)
	e.ol.answerProject = result.Active // opened after the pass read it
	if st := e.run(t); st.Deleted != 0 || st.Kept != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestNoDeletionWithoutATakenWarning(t *testing.T) {
	p := project("p1", now.Add(-200*day))
	p.Mark = &Mark{WarnedAt: now.Add(-100 * day), DueAt: now.Add(-10 * day), Activity: p.LastActivity(), Key: "k", Notify: ""}
	e := newEnv(t, nil, p)
	if st := e.run(t); st.Deleted != 0 || st.Kept != 1 || len(e.ol.deleted) != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestFailedWarningLeavesNoMark(t *testing.T) {
	e := newEnv(t, nil, project("p1", now.Add(-91*day)))
	e.n.sendErr = errors.New("502")
	if _, err := e.c.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if e.ps.find("p1").Mark != nil {
		t.Fatal("marked without a taken warning")
	}
	// A duplicate (sent before, mark lost) counts as taken.
	e.n.sendErr, e.n.outcome = nil, notify.Duplicate
	e.run(t)
	if mk := e.ps.find("p1").Mark; mk == nil || mk.Notify != notify.Duplicate {
		t.Fatalf("%+v", mk)
	}
}

func TestNothingHappensWhenContactIsUncertain(t *testing.T) {
	for name, set := range map[string]func(*env){
		"mongo":  func(e *env) { e.ps.pingErr = errors.New("down") },
		"notify": func(e *env) { e.n.healthErr = errors.New("down") },
	} {
		t.Run(name, func(t *testing.T) {
			p := project("p1", now.Add(-200*day))
			p.Mark = &Mark{WarnedAt: now.Add(-100 * day), DueAt: now.Add(-10 * day), Activity: p.LastActivity(), Key: "k", Notify: notify.Accepted}
			e := newEnv(t, nil, p, project("p2", now.Add(-91*day)))
			set(e)
			if _, err := e.c.Run(context.Background()); !errors.Is(err, errUncertain) {
				t.Fatalf("err %v", err)
			}
			if len(e.n.events) != 0 || len(e.ol.deleted) != 0 || len(e.ol.usersDeleted) != 0 {
				t.Fatal("acted")
			}
		})
	}
}

func TestDryRunOnlyCounts(t *testing.T) {
	p := project("p1", now.Add(-200*day))
	p.Mark = &Mark{WarnedAt: now.Add(-100 * day), DueAt: now.Add(-10 * day), Activity: p.LastActivity(), Key: "k", Notify: notify.Accepted}
	e := newEnv(t, osmgt.Static{}, p, project("p2", now.Add(-91*day)))
	e.c.Policy.DryRun = true
	st := e.run(t)
	if st.Warned != 1 || st.Deleted != 1 || st.AccountsDeleted != 1 {
		t.Fatalf("%+v", st)
	}
	if len(e.n.events) != 0 || len(e.ol.deleted) != 0 || len(e.ol.usersDeleted) != 0 || e.ol.expired != 0 || e.ps.find("p2").Mark != nil {
		t.Fatal("a dry run acted")
	}
}

func TestDeletionCap(t *testing.T) {
	var ps []Project
	for _, id := range []string{"a", "b", "c"} {
		p := project(id, now.Add(-200*day))
		p.Mark = &Mark{WarnedAt: now.Add(-100 * day), DueAt: now.Add(-10 * day), Activity: p.LastActivity(), Key: id, Notify: notify.Accepted}
		ps = append(ps, p)
	}
	e := newEnv(t, nil, ps...)
	e.c.Policy.MaxProjectDeletions = 2
	if st := e.run(t); st.Deleted != 2 || !st.Capped {
		t.Fatalf("%+v", st)
	}
}

func TestAccounts(t *testing.T) {
	// u2 has no access and no projects: deleted; u1 owns a project; the admin is never touched.
	e := newEnv(t, osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:kurs"}}}}, project("p1", now))
	st := e.run(t)
	if st.AccountsDeleted != 1 || len(e.ol.usersDeleted) != 1 || e.ol.usersDeleted[0] != "u2" {
		t.Fatalf("%+v %v", st, e.ol.usersDeleted)
	}
	// A deleted but restorable project still counts as owned.
	e = newEnv(t, osmgt.Static{}, project("p1", now))
	e.ps.owned = map[string]int{"u2": 1}
	e.run(t)
	if len(e.ol.usersDeleted) != 1 || e.ol.usersDeleted[0] != "u1" {
		t.Fatalf("%v", e.ol.usersDeleted)
	}
}

func TestAccountsStopWhenTheAccessRouteIsDown(t *testing.T) {
	e := newEnv(t, osmgt.Static{Err: errors.New("down")})
	if _, err := e.c.Run(context.Background()); err == nil {
		t.Fatal("no error")
	}
	if len(e.ol.usersDeleted) != 0 {
		t.Fatal("deleted without knowing access")
	}
}

func TestMetrics(t *testing.T) {
	m := NewMetrics()
	m.Observe(CleanupStats{Warned: 2, Deleted: 1, Reset: 1, AccountsDeleted: 3}, false, nil, now)
	m.Observe(CleanupStats{Warned: 5}, true, nil, now)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{`overleaf_sync_cleanup_actions_total{action="warned"} 2`, `overleaf_sync_cleanup_actions_total{action="accounts_deleted"} 3`, `overleaf_sync_cleanup_last_pass{count="warned"} 5`, "overleaf_sync_cleanup_dry_run 1", "overleaf_sync_cleanup_passes_total 2", "overleaf_sync_cleanup_last_pass_success 1"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
}

// u2 (c@x.de) has no access here: only group:kurs is granted.
func shortEnv(t *testing.T, projects ...Project) *env {
	t.Helper()
	e := newEnv(t, osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:kurs"}}}}, projects...)
	e.c.Policy.NoAccessInactiveAfter, e.c.Policy.NoAccessDeleteAfter = 30*day, 30*day
	return e
}

func ownedBy(p Project, owner string) Project {
	p.OwnerID = owner
	return p
}

func TestOwnerWithoutAccessHasShorterPeriods(t *testing.T) {
	// p1: owner u1 has access, 31 days untouched: nothing. p2: owner u2 without access, 31 days: warned with 30 days to go. p3: owner account gone: also short.
	e := shortEnv(t, project("p1", now.Add(-31*day)), ownedBy(project("p2", now.Add(-31*day)), "u2"), ownedBy(project("p3", now.Add(-29*day)), "gone"))
	st := e.run(t)
	if st.Warned != 1 || st.WarnedNoAccess != 1 || e.ps.find("p1").Mark != nil || e.ps.find("p3").Mark != nil {
		t.Fatalf("%+v", st)
	}
	mk := e.ps.find("p2").Mark
	if mk == nil || !mk.DueAt.Equal(now.Add(30*day)) || e.n.events[0].Data["inactive_months"] != 1 || e.n.events[0].Data["inactive_days"] != 30 || e.n.events[0].Data["owner_no_access"] != true {
		t.Fatalf("mark %+v data %+v", mk, e.n.events[0].Data)
	}
	e.now = now.Add(30 * day)
	st = e.run(t)
	if st.Deleted != 1 || len(e.ol.deleted) != 1 || e.ol.deleted[0] != "p2" {
		t.Fatalf("%+v deleted %v", st, e.ol.deleted)
	}
	if e.ps.find("p3").Mark == nil {
		t.Fatal("p3 of a deleted account not warned after 30 days")
	}
}

func TestOwnerWithAccessAgainIsNotDeletedEarly(t *testing.T) {
	e := shortEnv(t, ownedBy(project("p2", now.Add(-31*day)), "u2"))
	e.run(t)
	if e.ps.find("p2").Mark == nil {
		t.Fatal("not warned")
	}
	// u2 gets access back before the due date: the short mark is cleared, nothing is deleted, the normal periods apply from then on.
	e.c.Runner.Access = osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:kurs"}}, {Tokens: []string{"user:c@x.de"}}}}
	e.now = now.Add(30 * day)
	st := e.run(t)
	if st.Regained != 1 || st.Deleted != 0 || len(e.ol.deleted) != 0 || e.ps.find("p2").Mark != nil {
		t.Fatalf("%+v deleted %v", st, e.ol.deleted)
	}
	// 61 days untouched with access: still below the normal 90 days.
	e.now = now.Add(31 * day)
	if st = e.run(t); st.Warned != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestOwnerAccessUnknownKeepsNormalPeriods(t *testing.T) {
	e := shortEnv(t, ownedBy(project("p2", now.Add(-31*day)), "u2"))
	e.c.Runner.Access = osmgt.Static{Err: errors.New("down")}
	// The account part then stops the pass with an error (as before); the project part must not have warned with the short periods.
	st, _ := e.c.Run(context.Background())
	if st.Warned != 0 || e.ps.find("p2").Mark != nil {
		t.Fatalf("%+v", st)
	}
}
