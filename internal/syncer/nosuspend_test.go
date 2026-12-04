package syncer

import (
	"errors"
	"testing"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/projects"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
)

func TestDecideFeatures(t *testing.T) {
	full := access.Level{Access: true, CompileSeconds: 600, AI: false}
	if c := DecideFeatures(user("a"), access.Level{}); !c.Empty() {
		t.Errorf("no access: %+v, want nothing", c)
	}
	if c := DecideFeatures(user("a"), full); c.CompileTimeout == nil || *c.CompileTimeout != 600 || c.AIEnabled == nil || c.Suspend || c.Unsuspend {
		t.Errorf("access: %+v", c)
	}
	bySync := user("a")
	bySync.Suspended, bySync.SuspendedBySync = true, true
	if c := DecideFeatures(bySync, full); c.Unsuspend {
		t.Errorf("lifting is LiftOwn's job: %+v", c)
	}
}

func TestFullWithoutSuspendLiftsOnlyOwnSuspensions(t *testing.T) {
	bySync := user("sync")
	bySync.Suspended, bySync.SuspendedBySync = true, true
	byHand := user("hand")
	byHand.Suspended = true
	store := newStore(user("a"), user("none"), bySync, byHand)
	ps := projects.Static{Projects: []access.Project{{Members: []string{"user:a@example.org"}, CompileSeconds: 300}}}
	s, sess := newSyncer(store, ps, roleprovider.Static{})
	s.Suspend = false
	st, err := s.Full(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if store.users["sync"].Suspended {
		t.Error("the suspension of this service must be lifted")
	}
	if !store.users["hand"].Suspended {
		t.Error("a suspension set by hand must stay")
	}
	if store.users["none"].Suspended || st.Suspend != 0 || len(sess.closed) != 0 {
		t.Errorf("nobody may be suspended without SUSPEND: %+v, closed %v", st, sess.closed)
	}
	if st.Lifted != 1 {
		t.Errorf("lifted = %d, want 1", st.Lifted)
	}
	if store.users["a"].CompileTimeout != 300 {
		t.Errorf("features must still follow the level: %+v", store.users["a"])
	}
}

func TestFullWithoutSuspendLiftsEvenWhenProjectsUnknown(t *testing.T) {
	bySync := user("sync")
	bySync.Suspended, bySync.SuspendedBySync = true, true
	store := newStore(bySync, user("b"))
	s, _ := newSyncer(store, projects.Static{Err: errors.New("os-mgt-api down")}, roleprovider.Static{})
	s.Suspend = false
	st, err := s.Full(ctx)
	if err == nil {
		t.Fatal("want the error of the project list")
	}
	if store.users["sync"].Suspended || st.Lifted != 1 || store.applied != 1 {
		t.Fatalf("lifting needs no project list: %+v, applied %d", st, store.applied)
	}
}

func TestFullWithoutSuspendDryRunLiftsNothing(t *testing.T) {
	bySync := user("sync")
	bySync.Suspended, bySync.SuspendedBySync = true, true
	store := newStore(bySync)
	s, _ := newSyncer(store, projects.Static{Projects: []access.Project{}}, roleprovider.Static{})
	s.Suspend, s.DryRun = false, true
	st, err := s.Full(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !store.users["sync"].Suspended || st.Lifted != 1 {
		t.Fatalf("dry run counts but writes nothing: %+v", st)
	}
}

func TestOneWithoutSuspendNeverSuspends(t *testing.T) {
	store := newStore(user("a"))
	s, sess := newSyncer(store, projects.Static{Projects: []access.Project{}}, roleprovider.Static{})
	s.Suspend = false
	s.eventBudget = 10
	if err := s.One(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if store.users["a"].Suspended || len(sess.closed) != 0 {
		t.Fatal("the change stream path must not suspend without SUSPEND")
	}
}

func TestSoonHandlesAnAccountOncePerInterval(t *testing.T) {
	store := newStore(user("a"))
	ps := projects.Static{Projects: []access.Project{{Members: []string{"user:a@example.org"}, CompileSeconds: 240}}}
	s, _ := newSyncer(store, ps, roleprovider.Static{})
	s.Suspend = false
	now := time.Unix(1000, 0)
	s.Now = func() time.Time { return now }
	s.Soon(ctx, "a")
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		done := store.users["a"].CompileTimeout == 240
		s.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Soon did not set the features")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.mu.Lock()
	store.users["a"].CompileTimeout = 1
	s.mu.Unlock()
	s.Soon(ctx, "a")
	time.Sleep(50 * time.Millisecond)
	s.mu.Lock()
	again := store.users["a"].CompileTimeout
	s.mu.Unlock()
	if again != 1 {
		t.Fatal("a second Soon within SoonEvery must do nothing")
	}
	s.Soon(ctx, "")
}
