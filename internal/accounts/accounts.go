// Package accounts runs the jobs over all accounts of the Overleaf instance. Since 0.4.0 it only reads: a full run at start and every interval counts the accounts and asks os-mgt-api for each person, so the log shows how many have access; nothing is written. Per-person settings (compile time, AI assistant, storage) reach Overleaf with the access hook's answer (package hook), and who may log in is the hook's decision. Further jobs over the accounts, such as the cleanup of long inactive ones (a reminder after 12 months, then deletion), belong here as further runs over Store.
package accounts

import (
	"context"
	"errors"
	"fmt"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/osmgt"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.uber.org/zap"
)

// User is an Overleaf account as far as the jobs need it (collection users of the database sharelatex).
type User struct {
	// ID is the account's ObjectId in hex; it is what log lines name, never the address.
	ID      string
	Email   string
	IsAdmin bool
}

// Store reads the Overleaf accounts.
type Store interface {
	Users(ctx context.Context) ([]User, error)
}

// Stats are the counts of one run; they are what the log says about a run, no addresses, no ids.
type Stats struct {
	Users, Admins, Access, NoAccess, Unresolved int
}

// Runner holds the sources of the jobs.
type Runner struct {
	Store Store
	// Access is os-mgt-api's answer per person (GET /v1/areas/latex/access).
	Access osmgt.Source
	Roles  roleprovider.Resolver
	Log    *zap.SugaredLogger
}

// maxSourceFailures is how many accounts in a row os-mgt-api may fail to answer for before a run stops: it is down, and asking it for every account would only repeat that.
const maxSourceFailures = 3

// Full counts every account and asks for each non-admin person whether they have access. It stops after maxSourceFailures failures of os-mgt-api in a row.
func (r *Runner) Full(ctx context.Context) (Stats, error) {
	var st Stats
	if c, ok := r.Roles.(*roleprovider.Cached); ok {
		c.Forget()
	}
	users, err := r.Store.Users(ctx)
	if err != nil {
		return st, fmt.Errorf("accounts unreadable: %w", err)
	}
	st.Users = len(users)
	failures := 0
	for _, u := range users {
		if u.IsAdmin {
			st.Admins++
			continue
		}
		lvl, err := r.level(ctx, u)
		if err != nil {
			st.Unresolved++
			r.Log.Debugw("access unknown", "user", u.ID, "error", err)
			var se errSource
			if errors.As(err, &se) {
				if failures++; failures >= maxSourceFailures {
					return st, fmt.Errorf("LaTeX access unknown for %d accounts in a row: %w", failures, err)
				}
			}
			continue
		}
		failures = 0
		if lvl.Access {
			st.Access++
		} else {
			st.NoAccess++
		}
	}
	return st, nil
}

// errSource marks a failure of os-mgt-api, as against one of the role provider.
type errSource struct{ err error }

func (e errSource) Error() string { return e.err.Error() }
func (e errSource) Unwrap() error { return e.err }

func (r *Runner) level(ctx context.Context, u User) (access.Level, error) {
	tokens, err := r.Roles.Tokens(ctx, u.Email)
	if err != nil {
		return access.Level{}, err
	}
	lvl, err := r.Access.Access(ctx, access.NewTokenSet(u.Email, tokens).List())
	if err != nil {
		return access.Level{}, errSource{err}
	}
	return lvl, nil
}
