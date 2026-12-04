package hook

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.uber.org/zap"
)

const token = "0123456789abcdef-test"

// source is a project list that can change and fail, and counts its reads.
type source struct {
	mu    sync.Mutex
	list  []access.Project
	err   error
	reads int
}

func (s *source) ActiveLatexProjects(context.Context) ([]access.Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	return s.list, nil
}

// roles is a role provider that can change and counts its calls.
type roles struct {
	mu    sync.Mutex
	table map[string][]string
	err   error
	calls int
}

func (r *roles) Tokens(_ context.Context, email string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.table[email], nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func setup() (*Server, *source, *roles, *clock, *[]string) {
	src := &source{list: []access.Project{{ID: "p", Members: []string{"group:kurs", "user:solo@example.org"}}}}
	rp := &roles{table: map[string][]string{"member@example.org": {"user:member@example.org", "group:kurs#member"}}}
	c := &clock{t: time.Unix(1_000_000, 0)}
	allowed := &[]string{}
	s := &Server{
		Token: token,
		Decider: &Decider{
			Projects: &Projects{Source: src, MaxAge: 3 * time.Minute, MinRefresh: 15 * time.Second, StaleMax: 15 * time.Minute, Now: c.now},
			Roles:    &roleprovider.Cached{Next: rp, TTL: time.Minute, Now: c.now},
		},
		PortalURL: "https://self-service.example",
		Log:       zap.NewNop().Sugar(),
		OnAllow:   func(id string) { *allowed = append(*allowed, id) },
	}
	return s, src, rp, c, allowed
}

func post(t *testing.T, s *Server, auth string, body any) (int, Response) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, Path, strings.NewReader(string(b)))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var resp Response
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp
}

func TestAllowForAMemberOfALatexProject(t *testing.T) {
	s, _, _, _, allowed := setup()
	code, resp := post(t, s, "Bearer "+token, Request{Email: "Member@Example.org", UserID: "u1", Event: "login"})
	if code != 200 || resp.Action != "allow" {
		t.Fatalf("%d %+v", code, resp)
	}
	if len(*allowed) != 1 || (*allowed)[0] != "u1" {
		t.Fatalf("OnAllow got %v", *allowed)
	}
}

func TestAllowByOwnUserTokenWithoutRoleProviderEntry(t *testing.T) {
	s, _, _, _, _ := setup()
	if code, resp := post(t, s, "Bearer "+token, Request{Email: "solo@example.org"}); code != 200 || resp.Action != "allow" {
		t.Fatalf("%d %+v", code, resp)
	}
}

func TestDenyWithMessageAndLink(t *testing.T) {
	s, _, _, _, allowed := setup()
	code, resp := post(t, s, "Bearer "+token, Request{Email: "test-no-access@example.org", NewUser: true, Event: "login"})
	if code != 200 || resp.Action != "deny" {
		t.Fatalf("%d %+v", code, resp)
	}
	if resp.Message == nil || !strings.Contains(resp.Message.DE, "LaTeX-Projekt") || !strings.Contains(resp.Message.EN, "LaTeX project") {
		t.Errorf("message %+v", resp.Message)
	}
	if resp.Link == nil || resp.Link.URL != "https://self-service.example" || resp.Link.Label.DE == "" || resp.Link.Label.EN == "" {
		t.Errorf("link %+v", resp.Link)
	}
	if len(*allowed) != 0 {
		t.Errorf("OnAllow for a deny: %v", *allowed)
	}
}

func TestAdminIsAllowedWithoutLookup(t *testing.T) {
	s, src, rp, _, _ := setup()
	if code, resp := post(t, s, "Bearer "+token, Request{Email: "root@example.org", Admin: true}); code != 200 || resp.Action != "allow" {
		t.Fatalf("%d %+v", code, resp)
	}
	if src.reads != 0 || rp.calls != 0 {
		t.Fatal("an admin needs no lookup")
	}
}

func TestWrongOrMissingTokenIs401(t *testing.T) {
	s, src, _, _, _ := setup()
	for _, auth := range []string{"", "Bearer wrong", "Basic " + token, token} {
		if code, _ := post(t, s, auth, Request{Email: "member@example.org"}); code != http.StatusUnauthorized {
			t.Errorf("auth %q: %d, want 401", auth, code)
		}
	}
	s.Token = ""
	if code, _ := post(t, s, "Bearer ", Request{Email: "member@example.org"}); code != http.StatusUnauthorized {
		t.Errorf("empty server token must refuse everything: %d", code)
	}
	if src.reads != 0 {
		t.Error("nothing may be read before the token is checked")
	}
}

func TestBadRequests(t *testing.T) {
	s, _, _, _, _ := setup()
	if code, _ := post(t, s, "Bearer "+token, Request{}); code != http.StatusBadRequest {
		t.Errorf("without email: %d", code)
	}
	req := httptest.NewRequest(http.MethodPost, Path, strings.NewReader("{"))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("broken JSON: %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, Path, nil)
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}
}

func TestUnknownProjectsAreAnErrorNeverADeny(t *testing.T) {
	s, src, _, _, _ := setup()
	src.err = errors.New("os-mgt-api down")
	code, resp := post(t, s, "Bearer "+token, Request{Email: "member@example.org"})
	if code != http.StatusServiceUnavailable || resp.Action == "deny" {
		t.Fatalf("%d %+v, want 503 without a decision", code, resp)
	}
}

func TestUnknownTokensAreAnErrorNeverADeny(t *testing.T) {
	s, _, rp, _, _ := setup()
	rp.err = errors.New("role provider down")
	if code, _ := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); code != http.StatusServiceUnavailable {
		t.Fatalf("%d, want 503", code)
	}
}

func TestAStaleListStillAnswersForAWhile(t *testing.T) {
	s, src, _, c, _ := setup()
	if code, _ := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); code != 200 {
		t.Fatal(code)
	}
	src.err = errors.New("os-mgt-api down")
	c.t = c.t.Add(10 * time.Minute)
	if code, resp := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); code != 200 || resp.Action != "allow" {
		t.Fatalf("within StaleMax: %d %+v", code, resp)
	}
	c.t = c.t.Add(10 * time.Minute)
	if code, _ := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); code != http.StatusServiceUnavailable {
		t.Fatalf("past StaleMax: %d, want 503", code)
	}
}

func TestAPersonWithoutAccessMakesBothSourcesBeAskedAgain(t *testing.T) {
	s, src, rp, c, _ := setup()
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "new@example.org"}); resp.Action != "deny" {
		t.Fatalf("%+v", resp)
	}
	// the person joins the course group; the kept list and tokens are still young
	rp.mu.Lock()
	rp.table["new@example.org"] = []string{"group:kurs"}
	rp.mu.Unlock()
	c.t = c.t.Add(20 * time.Second)
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "new@example.org"}); resp.Action != "allow" {
		t.Fatalf("after joining: %+v", resp)
	}
	// a new project for somebody else: read again on demand, but not more often than MinRefresh
	readsBefore := src.reads
	post(t, s, "Bearer "+token, Request{Email: "other@example.org"})
	post(t, s, "Bearer "+token, Request{Email: "other@example.org"})
	if src.reads-readsBefore > 1 {
		t.Fatalf("project list read %d times within MinRefresh", src.reads-readsBefore)
	}
}

func TestMembersAreAnsweredFromTheKeptList(t *testing.T) {
	s, src, _, _, _ := setup()
	for range 5 {
		post(t, s, "Bearer "+token, Request{Email: "member@example.org"})
	}
	if src.reads != 1 {
		t.Fatalf("project list read %d times, want 1", src.reads)
	}
}

func TestHealthz(t *testing.T) {
	s, _, _, _, _ := setup()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
}
