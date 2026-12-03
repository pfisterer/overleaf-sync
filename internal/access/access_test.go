package access

import "testing"

func TestCanonical(t *testing.T) {
	cases := map[string]string{
		" User:Alice@Example.org ":   "user:alice@example.org",
		"group:Dualis-X#member":      "group:dualis-x",
		"group:dualis-x#Studierende": "group:dualis-x#studierende",
		"group:x#":                   "group:x",
		"":                           "",
	}
	for in, want := range cases {
		if got := Canonical(in); got != want {
			t.Errorf("Canonical(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestComputeNoProjectNoAccess(t *testing.T) {
	l := Compute(NewTokenSet("a@x.de", nil), nil)
	if l.Access || l.Projects != 0 {
		t.Fatalf("got %+v, want no access", l)
	}
}

func TestComputeOwnUserTokenAlwaysCounts(t *testing.T) {
	// The role provider may not know the address at all; the person's own user token still matches.
	l := Compute(NewTokenSet("A@X.de", nil), []Project{{Members: []string{"user:a@x.de"}, CompileSeconds: 240, AI: true}})
	if !l.Access || l.CompileSeconds != 240 || !l.AI {
		t.Fatalf("got %+v", l)
	}
}

func TestComputeMaximumOverProjects(t *testing.T) {
	tokens := NewTokenSet("a@x.de", []string{"user:a@x.de", "group:kurs-1", "group:kurs-1#studierende", "group:standort-ma"})
	projects := []Project{
		{ID: "p1", Members: []string{"group:kurs-1#studierende"}, CompileSeconds: 120, AI: false},
		{ID: "p2", Members: []string{"group:standort-ma"}, CompileSeconds: 600, AI: false},
		{ID: "p3", Members: []string{"user:b@x.de"}, CompileSeconds: 900, AI: true},
		{ID: "p4", Members: []string{"group:kurs-1#member"}, CompileSeconds: 60, AI: true},
	}
	l := Compute(tokens, projects)
	if !l.Access || l.Projects != 3 || l.CompileSeconds != 600 || !l.AI {
		t.Fatalf("got %+v, want access via p1, p2, p4 with 600 s and AI", l)
	}
}

func TestComputeRelationMustMatch(t *testing.T) {
	// A student of the course is not a lecturer of it.
	tokens := NewTokenSet("a@x.de", []string{"group:kurs-1", "group:kurs-1#studierende"})
	l := Compute(tokens, []Project{{Members: []string{"group:kurs-1#dozent"}, CompileSeconds: 300}})
	if l.Access {
		t.Fatalf("got %+v, want no access", l)
	}
}

func TestComputeDefaultCompileSeconds(t *testing.T) {
	l := Compute(NewTokenSet("a@x.de", nil), []Project{{Members: []string{"user:a@x.de"}}})
	if !l.Access || l.CompileSeconds != DefaultCompileSeconds || l.AI {
		t.Fatalf("got %+v", l)
	}
}

func TestComputeAIOffInEveryProject(t *testing.T) {
	tokens := NewTokenSet("a@x.de", []string{"group:g"})
	l := Compute(tokens, []Project{{Members: []string{"group:g"}, CompileSeconds: 180, AI: false}, {Members: []string{"user:a@x.de"}, CompileSeconds: 60, AI: false}})
	if !l.Access || l.AI || l.CompileSeconds != 180 {
		t.Fatalf("got %+v", l)
	}
}
