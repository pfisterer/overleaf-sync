// Package access holds what a person may do in Overleaf (Level) and the token spelling both sides compare. The decision itself is os-mgt-api's (GET /v1/areas/latex/access, package osmgt): root admins, and whoever an auto-approve budget of the portal grants LaTeX at once; no LaTeX project is needed.
package access

import (
	"slices"
	"strings"
)

// Level is what a person gets.
type Level struct {
	// Access is false when the portal grants the person no LaTeX.
	Access bool
	// CompileSeconds is the time limit of one compile run (latex-compile-seconds, the most generous of the person's budgets).
	CompileSeconds int
	// AI is true when the AI assistant is on (latex-ai).
	AI bool
	// StorageMB is how many MB the projects the person owns may hold (latex-storage-mb, the most generous of the person's budgets); 0 means no limit in Overleaf.
	StorageMB int
}

// Canonical spells a token the way both sides compare it: trimmed, lower case, and "group:x#member" as plain "group:x" (the role provider's own rule: member is the relation every member holds).
func Canonical(token string) string {
	t := strings.ToLower(strings.TrimSpace(token))
	if g, ok := strings.CutSuffix(t, "#member"); ok && strings.HasPrefix(g, "group:") {
		return g
	}
	return strings.TrimSuffix(t, "#")
}

// TokenSet is a person's tokens in canonical spelling.
type TokenSet map[string]struct{}

// NewTokenSet builds the set from the role provider's tokens of the person plus their own "user:<email>", which a lookup of an address the role provider does not know may not include.
func NewTokenSet(email string, tokens []string) TokenSet {
	s := make(TokenSet, len(tokens)+1)
	if e := strings.ToLower(strings.TrimSpace(email)); e != "" {
		s["user:"+e] = struct{}{}
	}
	for _, t := range tokens {
		if c := Canonical(t); c != "" {
			s[c] = struct{}{}
		}
	}
	return s
}

// Has reports whether the set holds token (in any spelling).
func (s TokenSet) Has(token string) bool {
	_, ok := s[Canonical(token)]
	return ok
}

// List is the set as a sorted list, what os-mgt-api is asked with.
func (s TokenSet) List() []string {
	out := make([]string, 0, len(s))
	for t := range s {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}
