package access

import (
	"slices"
	"testing"
)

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

func TestTokenSet(t *testing.T) {
	// The role provider may not know the address at all; the person's own user token is always there.
	s := NewTokenSet(" A@X.de ", []string{"group:kurs-1#member", "GROUP:kurs-1", "group:kurs-1#studierende", " "})
	if got := s.List(); !slices.Equal(got, []string{"group:kurs-1", "group:kurs-1#studierende", "user:a@x.de"}) {
		t.Errorf("List = %v", got)
	}
	if !s.Has("User:A@x.de") || s.Has("group:kurs-1#dozent") {
		t.Error("Has")
	}
}
