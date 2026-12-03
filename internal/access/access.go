// Package access decides what a person may do in Overleaf from the LaTeX projects of the self-service portal: whoever is a member (any role) of an active LaTeX project has access, and the level is the maximum over all of them.
package access

import "strings"

// Defaults of the portal's resources, used when a project does not carry a value.
const (
	DefaultCompileSeconds = 180
	DefaultAI             = true
)

// Project is an active LaTeX project of the portal, as far as this service needs it.
type Project struct {
	// ID is only for log lines and tests.
	ID string
	// Members are the project's member tokens in the portal's spelling: "user:<email>", "group:<id>" or "group:<id>#<relation>", in any role.
	Members []string
	// CompileSeconds is latex-compile-seconds: the time limit of one compile run.
	CompileSeconds int
	// AI is latex-ai: the AI assistant is on.
	AI bool
}

// Level is what a person gets.
type Level struct {
	// Access is false when no active LaTeX project names the person.
	Access bool
	// CompileSeconds is the maximum over the person's projects.
	CompileSeconds int
	// AI is true when any of the person's projects allows it.
	AI bool
	// Projects is the number of matching projects, for log counts.
	Projects int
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

// Compute is the person's level over projects: every project with a member token the person holds counts, the compile time is the largest, the AI assistant is on if any project allows it.
func Compute(tokens TokenSet, projects []Project) Level {
	var l Level
	for _, p := range projects {
		if !matches(tokens, p.Members) {
			continue
		}
		l.Access = true
		l.Projects++
		secs := p.CompileSeconds
		if secs <= 0 {
			secs = DefaultCompileSeconds
		}
		if secs > l.CompileSeconds {
			l.CompileSeconds = secs
		}
		if p.AI {
			l.AI = true
		}
	}
	return l
}

func matches(tokens TokenSet, members []string) bool {
	for _, m := range members {
		if tokens.Has(m) {
			return true
		}
	}
	return false
}
