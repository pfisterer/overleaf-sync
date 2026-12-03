package syncer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/projects"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.uber.org/zap"
)

// Store reads and writes the Overleaf accounts.
type Store interface {
	Users(ctx context.Context) ([]User, error)
	// User returns one account; ok is false when it no longer exists.
	User(ctx context.Context, id string) (u User, ok bool, err error)
	// Apply writes c. A suspension is written only if the account is still active and not an admin, a lifting only if this service set the suspension; applied tells whether the account was changed as asked.
	Apply(ctx context.Context, u User, c Change) (applied bool, err error)
	// ProjectsOf lists the ids of the projects the account owns or is a member of, for closing open editors.
	ProjectsOf(ctx context.Context, id string) ([]string, error)
}

// Sessions ends what a suspended account still has open.
type Sessions interface {
	// Close deletes the account's web sessions and disconnects its editors in projectIDs; it returns the number of sessions deleted.
	Close(ctx context.Context, userID string, projectIDs []string) (int, error)
}

// Guard stops a run that would suspend implausibly many accounts: more than Fraction of the active non-admin accounts AND more than Min of them. A role provider or os-mgt-api that answers with an empty world would otherwise lock everybody out.
type Guard struct {
	Fraction float64
	Min      int
}

// Trips reports whether suspending n of eligible accounts is too much.
func (g Guard) Trips(n, eligible int) bool {
	return n > g.Min && float64(n) > g.Fraction*float64(eligible)
}

// budget is how many accounts the change stream may suspend between two full runs.
func (g Guard) budget(eligible int) int {
	return max(g.Min, int(math.Floor(g.Fraction*float64(eligible))))
}

// ErrMassSuspension is returned by a full run the guard stopped.
var ErrMassSuspension = errors.New("mass suspension refused")

// Stats are the counts of one run; they are what the log says about a run, no addresses, no ids.
type Stats struct {
	Users, Admins, Access, NoAccess, Unresolved int
	Eligible                                    int
	CompileTimeout, AI, Suspend, Unsuspend      int
	Unchanged, Failed, SessionsClosed           int
	Projects                                    int
	DryRun, Aborted                             bool
}

// Syncer holds the sources and the state between runs. Full runs and single accounts are serialised by one mutex: the service is small, and two writers to one account would only race.
type Syncer struct {
	Store    Store
	Sessions Sessions
	Projects projects.Source
	Roles    roleprovider.Resolver
	Log      *zap.SugaredLogger
	DryRun   bool
	Guard    Guard
	// ProjectsMaxAge is how old the project list may be for a single account; older, it is read again (and the account skipped if that fails).
	ProjectsMaxAge time.Duration
	Now            func() time.Time

	mu         sync.Mutex
	projects   []access.Project
	projectsAt time.Time
	// eventBudget is set by every full run that passed the guard; until the first one, the change stream suspends nobody.
	eventBudget      int
	eventSuspensions int
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

type planned struct {
	user   User
	level  access.Level
	change Change
}

// Full compares every account. Nothing is written when the project list cannot be read or the guard trips; an account whose tokens cannot be read is left as it is.
func (s *Syncer) Full(ctx context.Context) (Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{DryRun: s.DryRun}
	if c, ok := s.Roles.(*roleprovider.Cached); ok {
		c.Forget()
	}
	list, err := s.Projects.ActiveLatexProjects(ctx)
	if err != nil {
		return st, fmt.Errorf("LaTeX projects unknown, nothing changed: %w", err)
	}
	s.projects, s.projectsAt = list, s.now()
	st.Projects = len(list)
	users, err := s.Store.Users(ctx)
	if err != nil {
		return st, fmt.Errorf("accounts unreadable, nothing changed: %w", err)
	}
	st.Users = len(users)
	var plan []planned
	for _, u := range users {
		if u.IsAdmin {
			st.Admins++
		} else if !u.Suspended {
			st.Eligible++
		}
		lvl, err := s.level(ctx, u)
		if err != nil {
			st.Unresolved++
			s.Log.Debugw("tokens unknown, account left as it is", "user", u.ID, "error", err)
			continue
		}
		if lvl.Access {
			st.Access++
		} else {
			st.NoAccess++
		}
		c := Decide(u, lvl)
		if c.Empty() {
			st.Unchanged++
			continue
		}
		plan = append(plan, planned{user: u, level: lvl, change: c})
	}
	suspend := 0
	for _, p := range plan {
		if p.change.Suspend {
			suspend++
		}
	}
	if s.Guard.Trips(suspend, st.Eligible) {
		st.Aborted = true
		st.Suspend = suspend
		s.Log.Errorw("ALARM: full run would suspend too many accounts, nothing changed", "would_suspend", suspend, "eligible", st.Eligible, "fraction", s.Guard.Fraction, "min", s.Guard.Min, "projects", st.Projects, "unresolved", st.Unresolved)
		return st, ErrMassSuspension
	}
	for _, p := range plan {
		s.apply(ctx, p, &st)
	}
	s.eventBudget, s.eventSuspensions = s.Guard.budget(st.Eligible), 0
	return st, nil
}

// One compares a single account, as the change stream reports it.
func (s *Syncer) One(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.projectsAt.IsZero() || s.now().Sub(s.projectsAt) > s.ProjectsMaxAge {
		list, err := s.Projects.ActiveLatexProjects(ctx)
		if err != nil {
			return fmt.Errorf("LaTeX projects unknown, account left as it is: %w", err)
		}
		s.projects, s.projectsAt = list, s.now()
	}
	u, ok, err := s.Store.User(ctx, id)
	if err != nil || !ok {
		return err
	}
	lvl, err := s.level(ctx, u)
	if err != nil {
		return fmt.Errorf("tokens unknown, account left as it is: %w", err)
	}
	c := Decide(u, lvl)
	if c.Empty() {
		return nil
	}
	if c.Suspend {
		if s.eventSuspensions >= s.eventBudget {
			s.Log.Errorw("ALARM: change stream suspended too many accounts since the last full run, this one waits for the next full run", "user", u.ID, "budget", s.eventBudget)
			return nil
		}
		s.eventSuspensions++
	}
	var st Stats
	s.apply(ctx, planned{user: u, level: lvl, change: c}, &st)
	return nil
}

func (s *Syncer) level(ctx context.Context, u User) (access.Level, error) {
	tokens, err := s.Roles.Tokens(ctx, u.Email)
	if err != nil {
		return access.Level{}, err
	}
	return access.Compute(access.NewTokenSet(u.Email, tokens), s.projects), nil
}

func (s *Syncer) apply(ctx context.Context, p planned, st *Stats) {
	c := p.change
	count := func() {
		if c.CompileTimeout != nil {
			st.CompileTimeout++
		}
		if c.AIEnabled != nil {
			st.AI++
		}
		if c.Suspend {
			st.Suspend++
		}
		if c.Unsuspend {
			st.Unsuspend++
		}
	}
	fields := []any{"user", p.user.ID, "suspend", c.Suspend, "unsuspend", c.Unsuspend}
	if c.CompileTimeout != nil {
		fields = append(fields, "compile_timeout", *c.CompileTimeout)
	}
	if c.AIEnabled != nil {
		fields = append(fields, "ai", *c.AIEnabled)
	}
	if s.DryRun {
		count()
		s.Log.Debugw("dry run: would change account", fields...)
		return
	}
	applied, err := s.Store.Apply(ctx, p.user, c)
	if err != nil {
		st.Failed++
		s.Log.Warnw("account not changed", append(fields, "error", err)...)
		return
	}
	if !applied {
		st.Unchanged++
		return
	}
	count()
	s.Log.Infow("account changed", fields...)
	if c.Suspend {
		ids, err := s.Store.ProjectsOf(ctx, p.user.ID)
		if err != nil {
			s.Log.Warnw("projects of a suspended account unknown, editors stay connected until they reconnect", "user", p.user.ID, "error", err)
		}
		n, err := s.Sessions.Close(ctx, p.user.ID, ids)
		if err != nil {
			s.Log.Warnw("sessions of a suspended account not closed", "user", p.user.ID, "error", err)
		}
		st.SessionsClosed += n
	}
}
