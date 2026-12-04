// Package syncer brings the Overleaf accounts in line with what the portal grants each person in LaTeX (os-mgt-api, package osmgt): a full run over all accounts at start and on every interval, and single accounts as the change stream reports them.
package syncer

import "github.com/pfisterer/overleaf-sync/internal/access"

// User is an Overleaf account as far as the decision needs it (collection users of the database sharelatex).
type User struct {
	// ID is the account's ObjectId in hex; it is what log lines name, never the address.
	ID    string
	Email string
	// IsAdmin is Overleaf's isAdmin: such an account is never suspended by this service.
	IsAdmin bool
	// Suspended is Overleaf's suspended: the login refuses it (AuthenticationController._finishLoginAsync), as do the OAuth and personal access tokens of git-bridge and MCP.
	Suspended bool
	// SuspendedBySync is set when this service suspended the account (overleafSync.suspendedAt). Only such a suspension is lifted again; one an admin set by hand stays.
	SuspendedBySync bool
	// CompileTimeout is features.compileTimeout in seconds, 0 when unset. Overleaf takes the time limit of a compile from the project OWNER's features (CompileManager._getUserCompileLimits).
	CompileTimeout int
	// AIEnabled is aiFeatures.enabled; Overleaf treats a missing value as on (User model default true, workbench refuses only === false).
	AIEnabled bool
}

// Change is what has to be written to one account. The zero value changes nothing.
type Change struct {
	CompileTimeout *int
	AIEnabled      *bool
	Suspend        bool
	Unsuspend      bool
}

// Empty reports whether nothing is to be written.
func (c Change) Empty() bool {
	return c.CompileTimeout == nil && c.AIEnabled == nil && !c.Suspend && !c.Unsuspend
}

// Decide is the rule, in one place:
//   - access: the compile time and the AI assistant follow the level; a suspension this service set is lifted.
//   - no access, admin: nothing is suspended; a suspension this service set earlier (before the account became admin) is lifted; the features stay as they are.
//   - no access, anybody else: the account is suspended unless it already is.
func Decide(u User, l access.Level) Change {
	var c Change
	switch {
	case l.Access:
		if u.CompileTimeout != l.CompileSeconds {
			secs := l.CompileSeconds
			c.CompileTimeout = &secs
		}
		if u.AIEnabled != l.AI {
			ai := l.AI
			c.AIEnabled = &ai
		}
		c.Unsuspend = u.Suspended && u.SuspendedBySync
	case u.IsAdmin:
		c.Unsuspend = u.Suspended && u.SuspendedBySync
	default:
		c.Suspend = !u.Suspended
	}
	return c
}

// DecideFeatures is the rule without suspensions (SUSPEND off, the access hook decides who may log in): the compile time and the AI assistant follow the level of a person with access; nothing else changes. Lifting this service's own suspensions is LiftOwn's job.
func DecideFeatures(u User, l access.Level) Change {
	c := Decide(u, l)
	c.Suspend, c.Unsuspend = false, false
	if !l.Access {
		return Change{}
	}
	return c
}
