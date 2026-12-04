package accounts

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/notify"
	"github.com/pfisterer/overleaf-sync/internal/overleaf/result"
)

// Project is an Overleaf project as far as the cleanup needs it.
type Project struct {
	ID, Name string
	// OwnerID is the owner's account id; Writers are the collaborators with write access (invited, and by read-write link).
	OwnerID string
	Writers []string
	// Created is the time in the project's ObjectId, the activity of a project nobody ever opened or edited.
	Created                 time.Time
	LastUpdated, LastOpened time.Time
	// Mark is the cleanup's state on the project after a warning, nil without one.
	Mark *Mark
}

// LastActivity is the last time anybody touched the project: edited (lastUpdated, maintained by Overleaf on every change of a doc or file, Git pushes included) or opened the editor (lastOpened, set on every open by anyone); its creation when neither is set.
func (p Project) LastActivity() time.Time {
	t := p.Created
	for _, x := range []time.Time{p.LastUpdated, p.LastOpened} {
		if x.After(t) {
			t = x
		}
	}
	return t
}

// Mark is the warning recorded on a project.
type Mark struct {
	WarnedAt, DueAt time.Time
	// Activity is the project's last activity the warning was about: any later activity resets everything.
	Activity time.Time
	// Key is the event key at the notification service; Notify its outcome (accepted or duplicate).
	Key, Notify string
}

// Record is one deletion kept in Mongo (collection overleafSyncDeletions): ids and times, no names or addresses.
type Record struct {
	Kind      string     `bson:"kind"`
	ID        string     `bson:"id"`
	WarnedAt  *time.Time `bson:"warnedAt,omitempty"`
	DueAt     *time.Time `bson:"dueAt,omitempty"`
	Notify    string     `bson:"notify,omitempty"`
	Key       string     `bson:"key,omitempty"`
	DeletedAt time.Time  `bson:"deletedAt"`
}

// ProjectStore is the cleanup's access to Overleaf's database.
type ProjectStore interface {
	Ping(ctx context.Context) error
	Projects(ctx context.Context) ([]Project, error)
	OwnedProjects(ctx context.Context) (map[string]int, error)
	SetMark(ctx context.Context, id string, m Mark) (bool, error)
	ClearMark(ctx context.Context, id string) error
	Record(ctx context.Context, r Record) error
}

// Deleter deletes through Overleaf itself (the fork's cleanup API).
type Deleter interface {
	DeleteProject(ctx context.Context, id string, lastActivity time.Time) (string, error)
	DeleteUser(ctx context.Context, id string) (string, error)
	Expire(ctx context.Context) error
}

// CleanupPolicy are the cleanup's rules (decided 04.12.2026): a project nobody touched for InactiveAfter gets one warning to its owner and writers; untouched for DeleteAfter more it is soft-deleted; an account without access and without projects is deleted.
type CleanupPolicy struct {
	// DryRun only counts: no warning, no mark, no deletion.
	DryRun bool
	// InactiveAfter is the time without activity before the warning (3 months); DeleteAfter the time after the warning before the deletion (3 months).
	InactiveAfter, DeleteAfter time.Duration
	// MaxWarnings, MaxProjectDeletions and MaxAccountDeletions cap one pass; what is left waits for the next pass.
	MaxWarnings, MaxProjectDeletions, MaxAccountDeletions int
	// ProjectURL is the link to a project, ProjectURL + id (https://sharelatex.services.dhbw.cloud/project/).
	ProjectURL string
	// Expire lets Overleaf expire deleted projects and accounts after their restore time (its own cron is off).
	Expire bool
}

// CleanupStats are the counts of one pass, what the log says about it. In a dry run Warned, Deleted and AccountsDeleted count what would have happened.
type CleanupStats struct {
	Projects, Inactive, Warned, WarnSkipped, Due, Deleted, Kept, Reset int
	Accounts, NoAccess, AccountsDeleted, AccessUnknown                 int
	Capped                                                             bool
}

// Fields are the counts as log fields.
func (s CleanupStats) Fields() []any {
	return []any{"projects", s.Projects, "inactive", s.Inactive, "warned", s.Warned, "warn_skipped", s.WarnSkipped, "due", s.Due, "deleted", s.Deleted, "kept", s.Kept, "reset", s.Reset, "accounts_candidates", s.Accounts, "accounts_no_access", s.NoAccess, "accounts_deleted", s.AccountsDeleted, "access_unknown", s.AccessUnknown, "capped", s.Capped}
}

// Cleanup is the job over projects and accounts, run after each full run.
type Cleanup struct {
	Runner   *Runner
	Projects ProjectStore
	Overleaf Deleter
	Notify   notify.Sender
	Policy   CleanupPolicy
	Now      func() time.Time
}

// errUncertain stops a pass before it does anything: Overleaf's database or the notification service did not answer just now.
var errUncertain = errors.New("not acting: contact uncertain")

// Run does one pass. Nothing happens unless Overleaf's database and the notification service both answered at its start; account deletion stops at the first person whose access cannot be read.
func (c *Cleanup) Run(ctx context.Context) (CleanupStats, error) {
	var st CleanupStats
	now := time.Now().UTC()
	if c.Now != nil {
		now = c.Now().UTC()
	}
	if err := c.Projects.Ping(ctx); err != nil {
		return st, fmt.Errorf("%w: Overleaf's database: %v", errUncertain, err)
	}
	if err := c.Notify.Healthy(ctx); err != nil {
		return st, fmt.Errorf("%w: notification service: %v", errUncertain, err)
	}
	users, err := c.Runner.Store.Users(ctx)
	if err != nil {
		return st, fmt.Errorf("accounts unreadable: %w", err)
	}
	byID := make(map[string]User, len(users))
	for _, u := range users {
		byID[u.ID] = u
	}
	projects, err := c.Projects.Projects(ctx)
	if err != nil {
		return st, fmt.Errorf("projects unreadable: %w", err)
	}
	st.Projects = len(projects)
	warned, deleted := 0, 0
	for _, p := range projects {
		act := p.LastActivity()
		if p.Mark != nil && act.After(p.Mark.Activity) {
			// Somebody came back: everything resets, a new warning is possible after the next inactive period.
			st.Reset++
			if !c.Policy.DryRun {
				if err := c.Projects.ClearMark(ctx, p.ID); err != nil {
					return st, fmt.Errorf("clearing a mark: %w", err)
				}
				// The warning is answered; what of it has not gone out yet is dropped. Best effort: the next key differs anyway.
				_, _ = c.Notify.Send(ctx, notify.Event{Type: notify.TypeDeletionPending, Key: p.Mark.Key, Resolve: true})
			}
			continue
		}
		switch {
		case p.Mark == nil && now.Sub(act) >= c.Policy.InactiveAfter:
			st.Inactive++
			if warned >= c.Policy.MaxWarnings {
				st.Capped = true
				continue
			}
			ok, err := c.warn(ctx, now, p, act, byID)
			if err != nil {
				return st, err
			}
			if ok {
				warned++
				st.Warned++
			} else {
				st.WarnSkipped++
			}
		case p.Mark != nil && !now.Before(p.Mark.DueAt):
			st.Due++
			// Only after a warning the notification service took.
			if !notify.Taken(p.Mark.Notify) {
				st.Kept++
				continue
			}
			if deleted >= c.Policy.MaxProjectDeletions {
				st.Capped = true
				continue
			}
			if c.Policy.DryRun {
				deleted++
				st.Deleted++
				continue
			}
			res, err := c.Overleaf.DeleteProject(ctx, p.ID, act)
			if err != nil {
				return st, fmt.Errorf("deleting a project: %w", err)
			}
			switch res {
			case result.Deleted:
				deleted++
				st.Deleted++
				w, d := p.Mark.WarnedAt, p.Mark.DueAt
				if err := c.Projects.Record(ctx, Record{Kind: "project", ID: p.ID, WarnedAt: &w, DueAt: &d, Notify: p.Mark.Notify, Key: p.Mark.Key, DeletedAt: now}); err != nil {
					c.Runner.Log.Warnw("deletion not recorded", "project", p.ID, "error", err)
				}
			case result.Active:
				st.Kept++
			case result.NotFound:
			default:
				return st, fmt.Errorf("deleting a project: unexpected answer %q", res)
			}
		}
	}
	if err := c.accounts(ctx, users, &st); err != nil {
		return st, err
	}
	if c.Policy.Expire && !c.Policy.DryRun {
		if err := c.Overleaf.Expire(ctx); err != nil {
			return st, fmt.Errorf("expiring deleted projects and accounts: %w", err)
		}
	}
	return st, nil
}

// warn sends the one warning for p to its owner and writers and records it once the notification service took it; false when nobody could be named or (in a dry run) nothing was sent.
func (c *Cleanup) warn(ctx context.Context, now time.Time, p Project, act time.Time, byID map[string]User) (bool, error) {
	seen := map[string]bool{}
	var rcpt []notify.Recipient
	for _, id := range append([]string{p.OwnerID}, p.Writers...) {
		u, ok := byID[id]
		if !ok || u.Email == "" || seen[u.Email] {
			continue
		}
		seen[u.Email] = true
		rcpt = append(rcpt, notify.Recipient{User: u.Email})
	}
	if len(rcpt) == 0 || c.Policy.DryRun {
		return c.Policy.DryRun && len(rcpt) > 0, nil
	}
	due := now.Add(c.Policy.DeleteAfter)
	// One key per inactive period: a duplicate after a crash between sending and marking is recognised, a new period after activity gets a new warning.
	key := "overleaf-deletion:" + p.ID + ":" + strconv.FormatInt(act.UnixMilli(), 10)
	months := int(math.Round(c.Policy.InactiveAfter.Hours() / 24 / 30))
	if months < 1 {
		months = 1
	}
	outcome, err := c.Notify.Send(ctx, notify.Event{
		Type: notify.TypeDeletionPending, Key: key, Class: "action", Recipients: rcpt, Due: &due,
		Object: &notify.Object{Kind: "overleaf-project", ID: p.ID, Name: p.Name, URL: strings.TrimRight(c.Policy.ProjectURL, "/") + "/" + p.ID},
		Data:   map[string]any{"delete_at": due.Format(time.RFC3339), "inactive_months": months},
	})
	if err != nil {
		return false, fmt.Errorf("sending a warning: %w", err)
	}
	if !notify.Taken(outcome) {
		return false, fmt.Errorf("sending a warning: outcome %q", outcome)
	}
	if _, err := c.Projects.SetMark(ctx, p.ID, Mark{WarnedAt: now, DueAt: due, Activity: act, Key: key, Notify: outcome}); err != nil {
		return false, fmt.Errorf("recording a warning: %w", err)
	}
	return true, nil
}

// accounts deletes the accounts of people who no longer have access and own no project (trashed and deleted but restorable ones included); never admins. It stops at the first person whose access is unknown.
func (c *Cleanup) accounts(ctx context.Context, users []User, st *CleanupStats) error {
	owned, err := c.Projects.OwnedProjects(ctx)
	if err != nil {
		return fmt.Errorf("owned projects unreadable: %w", err)
	}
	if rc, ok := c.Runner.Roles.(interface{ Forget() }); ok {
		rc.Forget()
	}
	deleted := 0
	for _, u := range users {
		if u.IsAdmin || owned[u.ID] > 0 {
			continue
		}
		st.Accounts++
		lvl, err := c.Runner.level(ctx, u)
		if err != nil {
			st.AccessUnknown++
			return fmt.Errorf("access route unavailable, no account deleted in this pass: %w", err)
		}
		if lvl.Access {
			continue
		}
		st.NoAccess++
		if deleted >= c.Policy.MaxAccountDeletions {
			st.Capped = true
			continue
		}
		deleted++
		if c.Policy.DryRun {
			st.AccountsDeleted++
			continue
		}
		res, err := c.Overleaf.DeleteUser(ctx, u.ID)
		if err != nil {
			return fmt.Errorf("deleting an account: %w", err)
		}
		if res == result.Deleted {
			st.AccountsDeleted++
			if err := c.Projects.Record(ctx, Record{Kind: "user", ID: u.ID, DeletedAt: time.Now().UTC()}); err != nil {
				c.Runner.Log.Warnw("deletion not recorded", "user", u.ID, "error", err)
			}
		}
	}
	return nil
}
