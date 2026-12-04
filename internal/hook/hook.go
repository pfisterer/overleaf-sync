// Package hook answers Overleaf's access hook (ACCESS_HOOK_URL of the Ayakaleaf fork): Overleaf asks at login and again while a person is active whether they may use it, and this service answers with os-mgt-api's answer for the person (package osmgt: root admins, and whoever an auto-approve budget of the portal grants LaTeX at once): allow with the person's settings (compile time, AI assistant, storage), which Overleaf writes to the account, or deny. Overleaf keeps the answers and applies its own failure policy when this service answers with an error.
package hook

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
	"github.com/pfisterer/overleaf-sync/internal/llmkey"
	"github.com/pfisterer/overleaf-sync/internal/osmgt"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.uber.org/zap"
)

// Path is where Overleaf posts.
const Path = "/v1/access"

// Request is what Overleaf posts. IDToken is the person's Keycloak ID token, only at a login (event "login"), handed on to llm-management-api for their LLM key; it is never logged.
type Request struct {
	Email   string `json:"email"`
	Sub     string `json:"sub"`
	UserID  string `json:"user_id"`
	NewUser bool   `json:"new_user"`
	Admin   bool   `json:"admin"`
	Event   string `json:"event"`
	IDToken string `json:"id_token,omitempty"`
}

// Text is a text in German and English.
type Text struct {
	DE string `json:"de"`
	EN string `json:"en"`
}

// Link is the link a deny shows.
type Link struct {
	URL   string `json:"url"`
	Label Text   `json:"label"`
}

// Features are the per-person settings an allow carries; Overleaf writes them to the account (features.compileTimeout, aiFeatures.enabled, features.storageQuotaMB) when they differ, at login and at every recheck.
type Features struct {
	// CompileTimeout is the time limit of one compile in seconds (latex-compile-seconds).
	CompileTimeout int `json:"compileTimeout"`
	// AIEnabled switches the AI assistant (latex-ai).
	AIEnabled bool `json:"aiEnabled"`
	// StorageQuotaMB is how many MB the projects the person owns may hold (latex-storage-mb); 0 means no limit.
	StorageQuotaMB int `json:"storageQuotaMB"`
}

// FeaturesOf is what an allow tells Overleaf for a level.
func FeaturesOf(l access.Level) *Features {
	return &Features{CompileTimeout: l.CompileSeconds, AIEnabled: l.AI, StorageQuotaMB: l.StorageMB}
}

// AI is the person's LLM key an allow at login carries, or why there is none: NoQuota when llm-management-api said definitely no key (no LLM tokens), with its reason. Overleaf keeps the key for the person's sessions and never writes it to its database. Missing in the answer: no key now (not at a login, or llm-management-api could not be asked), Overleaf keeps what it has.
type AI struct {
	APIKey  string `json:"apiKey,omitempty"`
	NoQuota bool   `json:"noQuota,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// Response is the answer: allow with the person's settings (and at login their LLM key), or deny with a message and a link.
type Response struct {
	Action   string    `json:"action"`
	Features *Features `json:"features,omitempty"`
	AI       *AI       `json:"ai,omitempty"`
	Message  *Text     `json:"message,omitempty"`
	Link     *Link     `json:"link,omitempty"`
}

// Deny builds the answer for a person without access, linking to the portal at portalURL.
func Deny(portalURL string) Response {
	return Response{
		Action: "deny",
		Message: &Text{
			DE: "Du hast noch keinen Zugang zu LaTeX. Den Zugang gibt ein Budget im Self-Service, das LaTeX für dich freigibt, etwa für deinen Kurs oder deinen Standort; ein Projekt brauchst du dafür nicht. Danach melde dich hier noch einmal an.",
			EN: "You have no access to LaTeX yet. Access comes from a budget in the self-service that grants LaTeX to you, for example for your course or your site; no project is needed. Then log in here again.",
		},
		Link: &Link{URL: portalURL, Label: Text{DE: "Zum Self-Service", EN: "Go to the self-service"}},
	}
}

// Decider decides one person, from their tokens (role provider) and os-mgt-api's answer for them, and keeps that answer per person: an allow MaxAge, a deny only MinRefresh (somebody may have just got LaTeX on a budget; a deny older than that is asked again, with fresh tokens). When os-mgt-api or the role provider fails, an answer younger than StaleMax still holds; older or none, the error goes to the caller (Overleaf then keeps its last decision): an unknown answer never denies anybody. A failing source is asked again for the same person at most every MinRefresh.
type Decider struct {
	Source     osmgt.Source
	Roles      *roleprovider.Cached
	MaxAge     time.Duration
	MinRefresh time.Duration
	StaleMax   time.Duration
	Now        func() time.Time

	mu      sync.Mutex
	entries map[string]*entry
}

type entry struct {
	level     access.Level
	at        time.Time // when level was answered; zero when never
	triedAt   time.Time
	lastError error
}

func (d *Decider) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// Level is the person's level; an error means unknown.
func (d *Decider) Level(ctx context.Context, email string) (access.Level, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	if d.entries == nil {
		d.entries = map[string]*entry{}
	}
	e := d.entries[email]
	if e == nil {
		d.prune(now)
		e = &entry{}
		d.entries[email] = e
	}
	if !e.at.IsZero() {
		age := now.Sub(e.at)
		if (e.level.Access && age < d.MaxAge) || (!e.level.Access && age < d.MinRefresh) {
			return e.level, nil
		}
	}
	if e.lastError != nil && now.Sub(e.triedAt) < d.MinRefresh {
		return d.fallback(e, now, e.lastError)
	}
	e.triedAt = now
	// A deny is asked with fresh tokens: the person may have just joined a group.
	resolve := d.Roles.Tokens
	if !e.at.IsZero() && !e.level.Access {
		resolve = d.Roles.Fresh
	}
	tokens, err := resolve(ctx, email)
	if err != nil {
		e.lastError = err
		return d.fallback(e, now, err)
	}
	lvl, err := d.Source.Access(ctx, access.NewTokenSet(email, tokens).List())
	if err != nil {
		e.lastError = err
		return d.fallback(e, now, err)
	}
	if !lvl.Access && e.level.Access {
		// From allow to deny: ask once more with fresh tokens before saying no.
		if tokens, err = d.Roles.Fresh(ctx, email); err == nil {
			lvl, err = d.Source.Access(ctx, access.NewTokenSet(email, tokens).List())
		}
		if err != nil {
			e.lastError = err
			return d.fallback(e, now, err)
		}
	}
	e.level, e.at, e.lastError = lvl, now, nil
	return lvl, nil
}

func (d *Decider) fallback(e *entry, now time.Time, err error) (access.Level, error) {
	if !e.at.IsZero() && now.Sub(e.at) < d.StaleMax {
		return e.level, nil
	}
	return access.Level{}, fmt.Errorf("LaTeX access unknown: %w", err)
}

// prune drops the answers nobody can use any more (older than StaleMax), so the map stays as small as the people active in the last minutes.
func (d *Decider) prune(now time.Time) {
	for k, e := range d.entries {
		last := e.at
		if e.triedAt.After(last) {
			last = e.triedAt
		}
		if now.Sub(last) >= max(d.StaleMax, d.MaxAge) {
			delete(d.entries, k)
		}
	}
}

// Server is the HTTP handler of the hook.
type Server struct {
	Token     string
	Decider   *Decider
	PortalURL string
	// Keys fetches a person's LLM key at login (with their ID token); nil = no keys in the answers.
	Keys llmkey.Source
	Log  *zap.SugaredLogger
	// MaxBody bounds the request body.
	MaxBody int64
}

// Handler returns the routes: POST /v1/access and GET /healthz.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+Path, s.access)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

func (s *Server) authorized(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && s.Token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) == 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) access(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	maxBody := s.MaxBody
	if maxBody <= 0 {
		maxBody = 64 << 10
	}
	var req Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	req.Email = strings.ToLower(strings.TrimSpace(req.Email))
	if req.Admin {
		// Overleaf asks for an admin only at login and only for their LLM key: they keep access and their settings, whatever this service could find out
		writeJSON(w, http.StatusOK, Response{Action: "allow", AI: s.aiKey(r.Context(), req)})
		return
	}
	if req.Email == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "email missing"})
		return
	}
	lvl, err := s.Decider.Level(r.Context(), req.Email)
	if err != nil {
		// unknown is not "no": Overleaf keeps its last decision
		s.Log.Warnw("access hook: decision unknown", "user", req.UserID, "event", req.Event, "error", err)
		status := http.StatusServiceUnavailable
		if errors.Is(err, context.Canceled) {
			status = http.StatusRequestTimeout
		}
		writeJSON(w, status, map[string]string{"error": "access unknown, try again later"})
		return
	}
	if !lvl.Access {
		s.Log.Infow("access hook: deny", "user", req.UserID, "event", req.Event, "new_user", req.NewUser)
		writeJSON(w, http.StatusOK, Deny(s.PortalURL))
		return
	}
	s.Log.Debugw("access hook: allow", "user", req.UserID, "event", req.Event, "compile_seconds", lvl.CompileSeconds, "ai", lvl.AI, "storage_mb", lvl.StorageMB)
	writeJSON(w, http.StatusOK, Response{Action: "allow", Features: FeaturesOf(lvl), AI: s.aiKey(r.Context(), req)})
}

// aiKey is the person's LLM key for an allow: only at a login with an ID token (a recheck carries none and Overleaf keeps the key it has). When llm-management-api fails, nil: the person is still let in, just without a key now. Neither the key nor the token is logged.
func (s *Server) aiKey(ctx context.Context, req Request) *AI {
	if s.Keys == nil || req.Event != "login" || req.IDToken == "" || req.Email == "" {
		return nil
	}
	res, err := s.Keys.UserKey(ctx, req.Email, req.Sub, req.IDToken)
	if err != nil {
		s.Log.Warnw("access hook: no LLM key for the login", "user", req.UserID, "admin", req.Admin, "error", err)
		return nil
	}
	if res.Key == "" {
		s.Log.Debugw("access hook: no LLM key (definite)", "user", req.UserID, "reason", res.Reason)
		return &AI{NoQuota: true, Reason: res.Reason}
	}
	s.Log.Debugw("access hook: LLM key handed on", "user", req.UserID)
	return &AI{APIKey: res.Key}
}
