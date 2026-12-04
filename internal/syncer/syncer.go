package syncer

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/osmgt"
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
	// Lifted counts the suspensions of this service lifted because SUSPEND is off.
	Lifted          int
	DryRun, Aborted bool
}

// Syncer holds the sources and the state between runs. Full runs and single accounts are serialised by one mutex: the service is small, and two writers to one account would only race.
type Syncer struct {
	Store    Store
	Sessions Sessions
	// Access is os-mgt-api's answer per person (GET /v1/areas/latex/access).
	Access osmgt.Source
	Roles  roleprovider.Resolver
	Log    *zap.SugaredLogger
	DryRun bool
	// Suspend is the old mode (SUSPEND): accounts without access are suspended. Off, the access hook of Overleaf decides who may log in, this service only sets the features and lifts the suspensions it set itself.
	Suspend bool
	Guard   Guard
	Now     func() time.Time

	mu sync.Mutex
	// SoonEvery bounds Soon per account (default 10m).
	SoonEvery time.Duration
	soonMu    sync.Mutex
	soon      map[string]time.Time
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

// maxSourceFailures is how many accounts in a row os-mgt-api may fail to answer for before a full run stops: it is down, and asking it for every account would only repeat that.
const maxSourceFailures = 3

// errSource marks a failure of os-mgt-api, as against one of the role provider.
type errSource struct{ err error }

func (e errSource) Error() string { return e.err.Error() }
func (e errSource) Unwrap() error { return e.err }

// Full compares every account. Nothing is written when os-mgt-api fails for several accounts in a row or the guard trips; an account whose tokens or answer cannot be read is left as it is.
func (s *Syncer) Full(ctx context.Context) (Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{DryRun: s.DryRun}
	if c, ok := s.Roles.(*roleprovider.Cached); ok {
		c.Forget()
	}
	users, err := s.Store.Users(ctx)
	if err != nil {
		return st, fmt.Errorf("accounts unreadable, nothing changed: %w", err)
	}
	st.Users = len(users)
	if !s.Suspend {
		// needs no answer of os-mgt-api: works while it is down
		users = s.liftOwn(ctx, users, &st)
	}
	var plan []planned
	failures, sourceFailed, resolved := 0, 0, 0
	var lastSourceErr error
	for _, u := range users {
		if u.IsAdmin {
			st.Admins++
		} else if !u.Suspended {
			st.Eligible++
		}
		lvl, err := s.level(ctx, u)
		if err != nil {
			st.Unresolved++
			s.Log.Debugw("access unknown, account left as it is", "user", u.ID, "error", err)
			var se errSource
			if errors.As(err, &se) {
				sourceFailed++
				lastSourceErr = err
				if failures++; failures >= maxSourceFailures {
					return st, fmt.Errorf("LaTeX access unknown for %d accounts in a row, nothing else changed: %w", failures, err)
				}
			}
			continue
		}
		failures = 0
		resolved++
		if lvl.Access {
			st.Access++
		} else {
			st.NoAccess++
		}
		c := s.decide(u, lvl)
		if c.Empty() {
			st.Unchanged++
			continue
		}
		plan = append(plan, planned{user: u, level: lvl, change: c})
	}
	if resolved == 0 && sourceFailed > 0 {
		return st, fmt.Errorf("LaTeX access unknown for every account, nothing else changed: %w", lastSourceErr)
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
		s.Log.Errorw("ALARM: full run would suspend too many accounts, nothing changed", "would_suspend", suspend, "eligible", st.Eligible, "fraction", s.Guard.Fraction, "min", s.Guard.Min, "unresolved", st.Unresolved)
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
	u, ok, err := s.Store.User(ctx, id)
	if err != nil || !ok {
		return err
	}
	lvl, err := s.level(ctx, u)
	if err != nil {
		return fmt.Errorf("access unknown, account left as it is: %w", err)
	}
	c := s.decide(u, lvl)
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

func (s *Syncer) decide(u User, l access.Level) Change {
	if s.Suspend {
		return Decide(u, l)
	}
	return DecideFeatures(u, l)
}

// liftOwn lifts every suspension this service set (overleafSync.suspendedAt), and only those: with SUSPEND off, nobody stays suspended by it. A suspension an admin set stays. It returns users with the lifted accounts marked active.
func (s *Syncer) liftOwn(ctx context.Context, users []User, st *Stats) []User {
	out := make([]User, len(users))
	copy(out, users)
	for i, u := range out {
		if !u.Suspended || !u.SuspendedBySync {
			continue
		}
		before := st.Unsuspend
		s.apply(ctx, planned{user: u, change: Change{Unsuspend: true}}, st)
		if st.Unsuspend > before {
			st.Lifted++
			if !s.DryRun {
				out[i].Suspended, out[i].SuspendedBySync = false, false
			}
		}
	}
	return out
}

// Soon compares one account in the background, at most once per SoonEvery for the same account: the access hook calls it for a person it let in, so that the features of a new account need not wait for the next full run (without the change stream).
func (s *Syncer) Soon(ctx context.Context, id string) {
	if id == "" {
		return
	}
	every := s.SoonEvery
	if every <= 0 {
		every = 10 * time.Minute
	}
	now := s.now()
	s.soonMu.Lock()
	if s.soon == nil {
		s.soon = map[string]time.Time{}
	}
	if last, ok := s.soon[id]; ok && now.Sub(last) < every {
		s.soonMu.Unlock()
		return
	}
	for k, t := range s.soon {
		if now.Sub(t) >= every {
			delete(s.soon, k)
		}
	}
	s.soon[id] = now
	s.soonMu.Unlock()
	go func() {
		if err := s.One(ctx, id); err != nil {
			s.Log.Debugw("account after access hook left as it is", "user", id, "error", err)
		}
	}()
}

func (s *Syncer) level(ctx context.Context, u User) (access.Level, error) {
	tokens, err := s.Roles.Tokens(ctx, u.Email)
	if err != nil {
		return access.Level{}, err
	}
	lvl, err := s.Access.Access(ctx, access.NewTokenSet(u.Email, tokens).List())
	if err != nil {
		return access.Level{}, errSource{err}
	}
	return lvl, nil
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
