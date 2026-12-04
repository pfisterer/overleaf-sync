// Package hook answers Overleaf's access hook (ACCESS_HOOK_URL of the Ayakaleaf fork): Overleaf asks at login and again while a person is active whether they may use it, and this service answers from the LaTeX projects of the portal, the same rule as the full runs (package access). Overleaf keeps the answers and applies its own failure policy when this service answers with an error.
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
	"github.com/pfisterer/overleaf-sync/internal/projects"
	"github.com/pfisterer/overleaf-sync/internal/roleprovider"
	"go.uber.org/zap"
)

// Path is where Overleaf posts.
const Path = "/v1/access"

// Request is what Overleaf posts.
type Request struct {
	Email   string `json:"email"`
	Sub     string `json:"sub"`
	UserID  string `json:"user_id"`
	NewUser bool   `json:"new_user"`
	Admin   bool   `json:"admin"`
	Event   string `json:"event"`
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

// Response is the answer: allow, or deny with a message and a link.
type Response struct {
	Action  string `json:"action"`
	Message *Text  `json:"message,omitempty"`
	Link    *Link  `json:"link,omitempty"`
}

// Deny builds the answer for a person without a LaTeX project, linking to the portal at portalURL.
func Deny(portalURL string) Response {
	return Response{
		Action: "deny",
		Message: &Text{
			DE: "Du hast noch keinen Zugang zu LaTeX. Den Zugang gibt ein LaTeX-Projekt im Self-Service: über deinen Kurs, deine Betreuung oder dein Budget. Danach melde dich hier noch einmal an.",
			EN: "You have no access to LaTeX yet. Access comes with a LaTeX project in the self-service: through your course, your supervision or your budget. Then log in here again.",
		},
		Link: &Link{URL: portalURL, Label: Text{DE: "Zum Self-Service", EN: "Go to the self-service"}},
	}
}

// Projects keeps the active LaTeX projects for MaxAge and reads them again on demand, at most every MinRefresh: a person without access by the kept list may have just got a project. When the source fails, a list younger than StaleMax still answers; older or none, the error goes to the caller (Overleaf then keeps its last decision): an unknown list never denies anybody.
type Projects struct {
	Source     projects.Source
	MaxAge     time.Duration
	MinRefresh time.Duration
	StaleMax   time.Duration
	Now        func() time.Time

	mu        sync.Mutex
	list      []access.Project
	at        time.Time
	triedAt   time.Time
	lastError error
}

func (p *Projects) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// Get returns the list, read again when older than MaxAge, or when force and the last read is older than MinRefresh.
func (p *Projects) Get(ctx context.Context, force bool) ([]access.Project, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	stale := p.at.IsZero() || now.Sub(p.at) >= p.MaxAge
	if !stale && !(force && now.Sub(p.triedAt) >= p.MinRefresh) {
		return p.list, nil
	}
	if !p.triedAt.IsZero() && now.Sub(p.triedAt) < p.MinRefresh && p.lastError != nil {
		// do not hammer a failing source; answer as the last try did
		return p.fallback(now, p.lastError)
	}
	p.triedAt = now
	list, err := p.Source.ActiveLatexProjects(ctx)
	if err != nil {
		p.lastError = err
		return p.fallback(now, err)
	}
	p.list, p.at, p.lastError = list, now, nil
	return list, nil
}

func (p *Projects) fallback(now time.Time, err error) ([]access.Project, error) {
	if !p.at.IsZero() && now.Sub(p.at) < p.StaleMax {
		return p.list, nil
	}
	return nil, fmt.Errorf("LaTeX projects unknown: %w", err)
}

// Decider decides one person.
type Decider struct {
	Projects *Projects
	Roles    *roleprovider.Cached
}

// Level is the person's level; an error means unknown (projects or tokens could not be read).
func (d *Decider) Level(ctx context.Context, email string) (access.Level, error) {
	list, err := d.Projects.Get(ctx, false)
	if err != nil {
		return access.Level{}, err
	}
	tokens, err := d.Roles.Tokens(ctx, email)
	if err != nil {
		return access.Level{}, err
	}
	lvl := access.Compute(access.NewTokenSet(email, tokens), list)
	if lvl.Access {
		return lvl, nil
	}
	// no access by what is kept: ask both sources again before saying no
	if list, err = d.Projects.Get(ctx, true); err != nil {
		return access.Level{}, err
	}
	if tokens, err = d.Roles.Fresh(ctx, email); err != nil {
		return access.Level{}, err
	}
	return access.Compute(access.NewTokenSet(email, tokens), list), nil
}

// Server is the HTTP handler of the hook.
type Server struct {
	Token     string
	Decider   *Decider
	PortalURL string
	Log       *zap.SugaredLogger
	// OnAllow is called with the Overleaf user id of every person let in, when Overleaf sends one (e.g. to set their features soon).
	OnAllow func(userID string)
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
		// Overleaf does not ask for admins; should it, they keep access
		writeJSON(w, http.StatusOK, Response{Action: "allow"})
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
	s.Log.Debugw("access hook: allow", "user", req.UserID, "event", req.Event, "projects", lvl.Projects)
	if s.OnAllow != nil && req.UserID != "" {
		s.OnAllow(req.UserID)
	}
	writeJSON(w, http.StatusOK, Response{Action: "allow"})
}
