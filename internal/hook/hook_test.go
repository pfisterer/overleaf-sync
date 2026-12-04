package hook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/llmkey"
	"github.com/pfisterer/overleaf-sync/internal/osmgt"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const token = "0123456789abcdef-test"

// source is os-mgt-api's access answer: grants that can change and fail; it counts its reads.
type source struct {
	mu     sync.Mutex
	grants []osmgt.Grant
	err    error
	reads  int
}

func (s *source) Access(ctx context.Context, tokens []string) (access.Level, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return osmgt.Static{Grants: s.grants, Err: s.err}.Access(ctx, tokens)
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

func setup() (*Server, *source, *roles, *clock) {
	src := &source{grants: []osmgt.Grant{{Tokens: []string{"group:kurs", "user:solo@example.org"}, CompileSeconds: 180, AI: true, StorageMB: 1024}}}
	rp := &roles{table: map[string][]string{"member@example.org": {"user:member@example.org", "group:kurs#member"}}}
	c := &clock{t: time.Unix(1_000_000, 0)}
	s := &Server{
		Token:     token,
		Decider:   &Decider{Source: src, Roles: &roleprovider.Cached{Next: rp, TTL: time.Minute, Now: c.now}, MaxAge: 3 * time.Minute, MinRefresh: 15 * time.Second, StaleMax: 15 * time.Minute, Now: c.now},
		PortalURL: "https://self-service.example",
		Log:       zap.NewNop().Sugar(),
	}
	return s, src, rp, c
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

func TestAllowWhenTheBudgetsGrantLaTeX(t *testing.T) {
	s, _, _, _ := setup()
	code, resp := post(t, s, "Bearer "+token, Request{Email: "Member@Example.org", UserID: "u1", Event: "login"})
	if code != 200 || resp.Action != "allow" {
		t.Fatalf("%d %+v", code, resp)
	}
	if resp.Features == nil || *resp.Features != (Features{CompileTimeout: 180, AIEnabled: true, StorageQuotaMB: 1024}) {
		t.Fatalf("features %+v", resp.Features)
	}
}

func TestAllowCarriesTheFeaturesAsOverleafReadsThem(t *testing.T) {
	b, _ := json.Marshal(Response{Action: "allow", Features: FeaturesOf(access.Level{Access: true, CompileSeconds: 600, StorageMB: 0})})
	if got := string(b); got != `{"action":"allow","features":{"compileTimeout":600,"aiEnabled":false,"storageQuotaMB":0}}` {
		t.Errorf("%s", got)
	}
	b, _ = json.Marshal(Deny("https://p"))
	if strings.Contains(string(b), "features") {
		t.Errorf("a deny carries features: %s", b)
	}
}

func TestAllowByOwnUserTokenWithoutRoleProviderEntry(t *testing.T) {
	s, _, _, _ := setup()
	if code, resp := post(t, s, "Bearer "+token, Request{Email: "solo@example.org"}); code != 200 || resp.Action != "allow" {
		t.Fatalf("%d %+v", code, resp)
	}
}

func TestDenyWithMessageAndLink(t *testing.T) {
	s, _, _, _ := setup()
	code, resp := post(t, s, "Bearer "+token, Request{Email: "test-no-access@example.org", NewUser: true, Event: "login"})
	if code != 200 || resp.Action != "deny" {
		t.Fatalf("%d %+v", code, resp)
	}
	if resp.Message == nil || !strings.Contains(resp.Message.DE, "Budget") || !strings.Contains(resp.Message.EN, "budget") {
		t.Errorf("message %+v", resp.Message)
	}
	if resp.Link == nil || resp.Link.URL != "https://self-service.example" || resp.Link.Label.DE == "" || resp.Link.Label.EN == "" {
		t.Errorf("link %+v", resp.Link)
	}
	if resp.Features != nil {
		t.Errorf("features for a deny: %+v", resp.Features)
	}
}

func TestAdminIsAllowedWithoutLookup(t *testing.T) {
	s, src, rp, _ := setup()
	if code, resp := post(t, s, "Bearer "+token, Request{Email: "root@example.org", Admin: true}); code != 200 || resp.Action != "allow" {
		t.Fatalf("%d %+v", code, resp)
	}
	if src.reads != 0 || rp.calls != 0 {
		t.Fatal("an admin needs no lookup")
	}
}

func TestWrongOrMissingTokenIs401(t *testing.T) {
	s, src, _, _ := setup()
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
	s, _, _, _ := setup()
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

func TestUnknownAccessIsAnErrorNeverADeny(t *testing.T) {
	s, src, _, _ := setup()
	src.err = errors.New("os-mgt-api down")
	code, resp := post(t, s, "Bearer "+token, Request{Email: "member@example.org"})
	if code != http.StatusServiceUnavailable || resp.Action == "deny" {
		t.Fatalf("%d %+v, want 503 without a decision", code, resp)
	}
}

func TestUnknownTokensAreAnErrorNeverADeny(t *testing.T) {
	s, _, rp, _ := setup()
	rp.err = errors.New("role provider down")
	if code, _ := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); code != http.StatusServiceUnavailable {
		t.Fatalf("%d, want 503", code)
	}
}

func TestAStaleAnswerStillHoldsForAWhile(t *testing.T) {
	s, src, _, c := setup()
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

func TestADenyIsAskedAgainSoonWithFreshTokens(t *testing.T) {
	s, src, rp, c := setup()
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "new@example.org"}); resp.Action != "deny" {
		t.Fatalf("%+v", resp)
	}
	// Within MinRefresh the deny holds, without asking.
	reads := src.reads
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "new@example.org"}); resp.Action != "deny" || src.reads != reads {
		t.Fatalf("%+v, reads %d -> %d", resp, reads, src.reads)
	}
	// The person joins the course group; the role provider's cache is still young, but a deny asks it afresh.
	rp.mu.Lock()
	rp.table["new@example.org"] = []string{"group:kurs"}
	rp.mu.Unlock()
	c.t = c.t.Add(20 * time.Second)
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "new@example.org"}); resp.Action != "allow" {
		t.Fatalf("after joining: %+v", resp)
	}
}

func TestAnAllowIsKeptMaxAgeThenAskedAgain(t *testing.T) {
	s, src, _, c := setup()
	for range 5 {
		post(t, s, "Bearer "+token, Request{Email: "member@example.org"})
	}
	if src.reads != 1 {
		t.Fatalf("asked %d times, want 1", src.reads)
	}
	// The budget no longer grants LaTeX: once MaxAge is over the person is denied.
	src.mu.Lock()
	src.grants = nil
	src.mu.Unlock()
	c.t = c.t.Add(4 * time.Minute)
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); resp.Action != "deny" {
		t.Fatalf("after MaxAge: %+v", resp)
	}
}

func TestAFailingSourceIsNotHammered(t *testing.T) {
	s, src, _, _ := setup()
	src.err = errors.New("os-mgt-api down")
	for range 5 {
		if code, _ := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); code != http.StatusServiceUnavailable {
			t.Fatalf("%d, want 503", code)
		}
	}
	if src.reads != 1 {
		t.Fatalf("asked %d times within MinRefresh, want 1", src.reads)
	}
}

func TestAnswersArePerPerson(t *testing.T) {
	s, _, _, _ := setup()
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "member@example.org"}); resp.Action != "allow" {
		t.Fatalf("%+v", resp)
	}
	if _, resp := post(t, s, "Bearer "+token, Request{Email: "test-no-access@example.org"}); resp.Action != "deny" {
		t.Fatalf("%+v", resp)
	}
}

func TestHealthz(t *testing.T) {
	s, _, _, _ := setup()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
}

// keys is llm-management-api's user-key answer: a key per e-mail, or an error; it records what it was asked with.
type keys struct {
	mu    sync.Mutex
	byKey map[string]string
	err   error
	asked []string
}

func (k *keys) UserKey(_ context.Context, email, sub, idToken string) (llmkey.Result, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.asked = append(k.asked, email+"|"+sub+"|"+idToken)
	if k.err != nil {
		return llmkey.Result{}, k.err
	}
	if key := k.byKey[email]; key != "" {
		return llmkey.Result{Key: key}, nil
	}
	return llmkey.Result{Reason: "no project with LLM tokens"}, nil
}

const idToken = "eyJhbGciOiJSUzI1NiJ9.secret-claims.secret-signature"

func withKeys(s *Server) (*keys, *observer.ObservedLogs) {
	k := &keys{byKey: map[string]string{"member@example.org": "sk-app-member", "admin@example.org": "sk-app-admin"}}
	core, logs := observer.New(zap.DebugLevel)
	s.Keys, s.Log = k, zap.New(core).Sugar()
	return k, logs
}

// The key never reaches the log, nor does the ID token.
func assertNoSecretsLogged(t *testing.T, logs *observer.ObservedLogs) {
	t.Helper()
	for _, e := range logs.All() {
		line := e.Message
		for k, v := range e.ContextMap() {
			line += " " + k + "=" + fmt.Sprint(v)
		}
		if strings.Contains(line, "sk-app-") || strings.Contains(line, "secret-claims") || strings.Contains(line, "secret-signature") {
			t.Fatalf("a secret was logged: %s", line)
		}
	}
}

// At login with an ID token the allow carries the person's LLM key, fetched with their token; without a token, at a recheck or on a deny, no key and llm-management-api is not asked.
func TestLoginAllowCarriesTheLLMKey(t *testing.T) {
	s, _, _, _ := setup()
	k, logs := withKeys(s)
	code, resp := post(t, s, "Bearer "+token, Request{Email: "Member@Example.org", Sub: "s-1", UserID: "u1", Event: "login", IDToken: idToken})
	if code != 200 || resp.Action != "allow" || resp.Features == nil || resp.AI == nil || resp.AI.APIKey != "sk-app-member" || resp.AI.NoQuota {
		t.Fatalf("%d %+v %+v", code, resp, resp.AI)
	}
	if len(k.asked) != 1 || k.asked[0] != "member@example.org|s-1|"+idToken {
		t.Fatalf("asked %v", k.asked)
	}
	for name, req := range map[string]Request{
		"recheck":             {Email: "member@example.org", Sub: "s-1", UserID: "u1", Event: "recheck", IDToken: idToken},
		"login without token": {Email: "member@example.org", Sub: "s-1", UserID: "u1", Event: "login"},
		"deny":                {Email: "stranger@example.org", Sub: "s-9", Event: "login", IDToken: idToken},
	} {
		if _, resp := post(t, s, "Bearer "+token, req); resp.AI != nil {
			t.Errorf("%s: %+v", name, resp.AI)
		}
	}
	if len(k.asked) != 1 {
		t.Fatalf("asked %v", k.asked)
	}
	assertNoSecretsLogged(t, logs)
}

// A person without LLM tokens is told so (the reason goes with it); when llm-management-api fails, the person is still let in with their settings, just without a key.
func TestLoginWithoutKey(t *testing.T) {
	s, src, _, _ := setup()
	src.grants = append(src.grants, osmgt.Grant{Tokens: []string{"user:solo@example.org"}, CompileSeconds: 60})
	k, logs := withKeys(s)
	_, resp := post(t, s, "Bearer "+token, Request{Email: "solo@example.org", Event: "login", IDToken: idToken})
	if resp.Action != "allow" || resp.AI == nil || resp.AI.APIKey != "" || !resp.AI.NoQuota || resp.AI.Reason == "" {
		t.Fatalf("no quota: %+v %+v", resp, resp.AI)
	}
	k.err = errors.New("llm-management-api: HTTP 502: upstream")
	code, resp := post(t, s, "Bearer "+token, Request{Email: "member@example.org", Event: "login", IDToken: idToken})
	if code != 200 || resp.Action != "allow" || resp.Features == nil || resp.AI != nil {
		t.Fatalf("failing key source: %d %+v %+v", code, resp, resp.AI)
	}
	assertNoSecretsLogged(t, logs)
}

// An admin is asked only for the key at login: allowed whatever happens, never looked up, the key when there is one.
func TestAdminLoginGetsTheKeyOnly(t *testing.T) {
	s, src, rp, _ := setup()
	k, logs := withKeys(s)
	_, resp := post(t, s, "Bearer "+token, Request{Email: "admin@example.org", Admin: true, Event: "login", IDToken: idToken})
	if resp.Action != "allow" || resp.Features != nil || resp.AI == nil || resp.AI.APIKey != "sk-app-admin" {
		t.Fatalf("%+v %+v", resp, resp.AI)
	}
	k.err = errors.New("down")
	if code, resp := post(t, s, "Bearer "+token, Request{Email: "admin@example.org", Admin: true, Event: "login", IDToken: idToken}); code != 200 || resp.Action != "allow" || resp.AI != nil {
		t.Fatalf("failing key source: %d %+v", code, resp)
	}
	if src.reads != 0 || rp.calls != 0 {
		t.Fatalf("an admin was looked up: %d %d", src.reads, rp.calls)
	}
	assertNoSecretsLogged(t, logs)
}
