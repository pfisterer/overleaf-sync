package syncer

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/osmgt"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.uber.org/zap"
)

// fakeStore keeps accounts in memory and applies changes with the same conditions as the Mongo store.
type fakeStore struct {
	users   map[string]*User
	order   []string
	applied int
	closed  []string
	err     error
}

func newStore(us ...User) *fakeStore {
	s := &fakeStore{users: map[string]*User{}}
	for _, u := range us {
		u := u
		s.users[u.ID] = &u
		s.order = append(s.order, u.ID)
	}
	return s
}

func (s *fakeStore) Users(context.Context) ([]User, error) {
	if s.err != nil {
		return nil, s.err
	}
	var out []User
	for _, id := range s.order {
		out = append(out, *s.users[id])
	}
	return out, nil
}

func (s *fakeStore) User(_ context.Context, id string) (User, bool, error) {
	u, ok := s.users[id]
	if !ok {
		return User{}, false, nil
	}
	return *u, true, nil
}

func (s *fakeStore) Apply(_ context.Context, u User, c Change) (bool, error) {
	cur := s.users[u.ID]
	if c.Suspend && (cur.Suspended || cur.IsAdmin) {
		return false, nil
	}
	if c.Unsuspend && !(cur.Suspended && cur.SuspendedBySync) {
		return false, nil
	}
	if c.CompileTimeout != nil {
		cur.CompileTimeout = *c.CompileTimeout
	}
	if c.AIEnabled != nil {
		cur.AIEnabled = *c.AIEnabled
	}
	if c.Suspend {
		cur.Suspended, cur.SuspendedBySync = true, true
	}
	if c.Unsuspend {
		cur.Suspended, cur.SuspendedBySync = false, false
	}
	s.applied++
	return true, nil
}

func (s *fakeStore) ProjectsOf(context.Context, string) ([]string, error) { return []string{"p"}, nil }

type fakeSessions struct{ closed []string }

func (f *fakeSessions) Close(_ context.Context, id string, _ []string) (int, error) {
	f.closed = append(f.closed, id)
	return 1, nil
}

func newSyncer(store *fakeStore, ps osmgt.Source, rp roleprovider.Resolver) (*Syncer, *fakeSessions) {
	sess := &fakeSessions{}
	return &Syncer{Store: store, Sessions: sess, Access: ps, Roles: rp, Log: zap.NewNop().Sugar(), Suspend: true, Guard: Guard{Fraction: 0.5, Min: 2}}, sess
}

func user(id string) User {
	return User{ID: id, Email: id + "@example.org", CompileTimeout: 180, AIEnabled: true}
}

var ctx = context.Background()

func TestDecide(t *testing.T) {
	full := access.Level{Access: true, CompileSeconds: 600, AI: false}
	if c := Decide(user("a"), full); c.CompileTimeout == nil || *c.CompileTimeout != 600 || c.AIEnabled == nil || *c.AIEnabled || c.Suspend || c.Unsuspend {
		t.Errorf("access: %+v", c)
	}
	if c := Decide(User{ID: "a", CompileTimeout: 600, AIEnabled: false}, full); !c.Empty() {
		t.Errorf("in line already: %+v", c)
	}
	if c := Decide(user("a"), access.Level{}); !c.Suspend {
		t.Errorf("no access must suspend: %+v", c)
	}
	byHand := user("a")
	byHand.Suspended = true
	if c := Decide(byHand, full); c.Unsuspend {
		t.Errorf("a suspension set by hand must stay: %+v", c)
	}
	bySync := byHand
	bySync.SuspendedBySync = true
	if c := Decide(bySync, full); !c.Unsuspend {
		t.Errorf("own suspension must be lifted on access: %+v", c)
	}
	if c := Decide(bySync, access.Level{}); !c.Empty() {
		t.Errorf("already suspended: %+v", c)
	}
}

func TestDecideAdminIsNeverSuspended(t *testing.T) {
	admin := user("root")
	admin.IsAdmin = true
	if c := Decide(admin, access.Level{}); !c.Empty() {
		t.Fatalf("admin without access: %+v, want nothing", c)
	}
	admin.Suspended, admin.SuspendedBySync = true, true
	if c := Decide(admin, access.Level{}); !c.Unsuspend {
		t.Fatalf("admin suspended by this service before becoming admin must be lifted: %+v", c)
	}
	admin = user("root")
	admin.IsAdmin = true
	if c := Decide(admin, access.Level{Access: true, CompileSeconds: 300, AI: true}); c.CompileTimeout == nil || *c.CompileTimeout != 300 {
		t.Fatalf("admin with access gets the level: %+v", c)
	}
}

func TestFullAppliesLevelsAndSuspends(t *testing.T) {
	admin := user("root")
	admin.IsAdmin = true
	store := newStore(user("a"), user("b"), user("c"), user("d"), user("e"), admin)
	ps := osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:kurs"}, CompileSeconds: 300, AI: false}, {Tokens: []string{"user:b@example.org", "user:c@example.org", "user:d@example.org"}, CompileSeconds: 120, AI: true}}}
	rp := roleprovider.Static{Table: map[string][]string{"a@example.org": {"user:a@example.org", "group:kurs"}}}
	s, sess := newSyncer(store, ps, rp)
	st, err := s.Full(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Access != 4 || st.NoAccess != 2 || st.Suspend != 1 || st.SessionsClosed != 1 || st.Admins != 1 {
		t.Fatalf("stats %+v", st)
	}
	if a := store.users["a"]; a.CompileTimeout != 300 || a.AIEnabled {
		t.Errorf("a = %+v", a)
	}
	if b := store.users["b"]; b.CompileTimeout != 120 || !b.AIEnabled {
		t.Errorf("b = %+v", b)
	}
	if !store.users["e"].Suspended || store.users["root"].Suspended {
		t.Errorf("e must be suspended, root not")
	}
	if len(sess.closed) != 1 || sess.closed[0] != "e" {
		t.Errorf("sessions closed for %v", sess.closed)
	}
}

func TestFullDryRunChangesNothing(t *testing.T) {
	store := newStore(user("a"), user("b"), user("c"), user("d"))
	s, sess := newSyncer(store, osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"user:a@example.org", "user:b@example.org", "user:c@example.org"}, CompileSeconds: 60}}}, roleprovider.Static{})
	s.DryRun = true
	st, err := s.Full(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if store.applied != 0 || len(sess.closed) != 0 {
		t.Fatalf("dry run wrote %d accounts, closed %v", store.applied, sess.closed)
	}
	if st.CompileTimeout != 3 || st.Suspend != 1 || !st.DryRun {
		t.Fatalf("dry run must still count: %+v", st)
	}
}

func TestFullFailSafeWhenAccessUnknown(t *testing.T) {
	store := newStore(user("a"), user("b"), user("c"), user("d"), user("e"))
	src := &counting{next: osmgt.Static{Err: errors.New("os-mgt-api down")}}
	s, _ := newSyncer(store, src, roleprovider.Static{})
	if _, err := s.Full(ctx); err == nil {
		t.Fatal("want an error")
	}
	if store.applied != 0 {
		t.Fatalf("wrote %d accounts without knowing their access", store.applied)
	}
	if src.calls != maxSourceFailures {
		t.Fatalf("asked os-mgt-api %d times, want to stop after %d failures in a row", src.calls, maxSourceFailures)
	}
}

func TestFullFailSafeWhenRoleProviderDown(t *testing.T) {
	// Everybody is in a group; the role provider is down. Nobody may be suspended, and nothing else written either.
	us := []User{}
	for i := range 10 {
		us = append(us, user(fmt.Sprint("u", i)))
	}
	store := newStore(us...)
	s, sess := newSyncer(store, osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:all"}, CompileSeconds: 300}}}, roleprovider.Static{Err: errors.New("connection refused")})
	st, err := s.Full(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if store.applied != 0 || len(sess.closed) != 0 || st.Unresolved != 10 || st.Suspend != 0 {
		t.Fatalf("applied %d, closed %v, stats %+v", store.applied, sess.closed, st)
	}
}

func TestFullFailSafePerAccount(t *testing.T) {
	store := newStore(user("a"), user("b"))
	rp := roleprovider.Static{Table: map[string][]string{"a@example.org": {"group:all"}}, Errors: map[string]error{"b@example.org": errors.New("timeout")}}
	s, _ := newSyncer(store, osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:all"}, CompileSeconds: 300}}}, rp)
	st, err := s.Full(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if store.users["b"].Suspended || store.users["a"].CompileTimeout != 300 || st.Unresolved != 1 {
		t.Fatalf("stats %+v", st)
	}
}

func TestFullMassSuspensionGuard(t *testing.T) {
	// os-mgt-api answers no access for everybody: everybody would be suspended.
	admin := user("root")
	admin.IsAdmin = true
	us := []User{admin}
	for i := range 10 {
		us = append(us, user(fmt.Sprint("u", i)))
	}
	store := newStore(us...)
	s, sess := newSyncer(store, osmgt.Static{Grants: []osmgt.Grant{}}, roleprovider.Static{})
	st, err := s.Full(ctx)
	if !errors.Is(err, ErrMassSuspension) || !st.Aborted || st.Suspend != 10 {
		t.Fatalf("err %v, stats %+v", err, st)
	}
	if store.applied != 0 || len(sess.closed) != 0 {
		t.Fatalf("guard tripped, but %d accounts were written", store.applied)
	}
	// The change stream may not suspend either after a refused run.
	if err := s.One(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if store.users["u1"].Suspended {
		t.Fatal("change stream suspended an account although no full run passed the guard")
	}
}

func TestGuardThresholds(t *testing.T) {
	g := Guard{Fraction: 0.5, Min: 2}
	cases := []struct {
		n, eligible int
		trips       bool
	}{
		{1, 1, false}, // a single new account without a project is normal
		{2, 2, false}, // at most Min
		{3, 4, true},  // 75 %
		{3, 6, false}, // exactly half
		{4, 6, true},  // two thirds
		{40, 100, false},
		{51, 100, true},
	}
	for _, c := range cases {
		if got := g.Trips(c.n, c.eligible); got != c.trips {
			t.Errorf("Trips(%d, %d) = %v, want %v", c.n, c.eligible, got, c.trips)
		}
	}
}

func TestOneUsesBudget(t *testing.T) {
	us := []User{}
	for i := range 6 {
		us = append(us, user(fmt.Sprint("u", i)))
	}
	store := newStore(us...)
	all := []string{}
	for i := range 6 {
		all = append(all, fmt.Sprintf("user:u%d@example.org", i))
	}
	src := &switchable{grants: []osmgt.Grant{{Tokens: all, CompileSeconds: 180}}}
	s, _ := newSyncer(store, src, roleprovider.Static{})
	now := time.Unix(0, 0)
	s.Now = func() time.Time { return now }
	if _, err := s.Full(ctx); err != nil {
		t.Fatal(err)
	}
	// Budget: max(2, floor(0.5*6)) = 3. Nobody has access any more; four accounts change.
	src.grants = nil
	now = now.Add(2 * time.Minute)
	for i := range 4 {
		if err := s.One(ctx, fmt.Sprint("u", i)); err != nil {
			t.Fatal(err)
		}
	}
	suspended := 0
	for _, u := range store.users {
		if u.Suspended {
			suspended++
		}
	}
	if suspended != 3 {
		t.Fatalf("suspended %d through the change stream, want the budget of 3", suspended)
	}
}

func TestOneFailSafe(t *testing.T) {
	store := newStore(user("a"))
	s, _ := newSyncer(store, osmgt.Static{Err: errors.New("down")}, roleprovider.Static{})
	s.eventBudget = 10
	if err := s.One(ctx, "a"); err == nil || store.users["a"].Suspended {
		t.Fatalf("err %v, suspended %v", err, store.users["a"].Suspended)
	}
	s2, _ := newSyncer(store, osmgt.Static{Grants: []osmgt.Grant{}}, roleprovider.Static{Err: errors.New("down")})
	s2.eventBudget = 10
	if err := s2.One(ctx, "a"); err == nil || store.users["a"].Suspended {
		t.Fatalf("err %v, suspended %v", err, store.users["a"].Suspended)
	}
	if err := s2.One(ctx, "gone"); err != nil {
		t.Fatalf("a deleted account is no error: %v", err)
	}
}

type switchable struct{ grants []osmgt.Grant }

func (s *switchable) Access(ctx context.Context, tokens []string) (access.Level, error) {
	return osmgt.Static{Grants: s.grants}.Access(ctx, tokens)
}

type counting struct {
	next  osmgt.Source
	calls int
}

func (c *counting) Access(ctx context.Context, tokens []string) (access.Level, error) {
	c.calls++
	return c.next.Access(ctx, tokens)
}
