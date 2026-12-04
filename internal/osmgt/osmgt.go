// Package osmgt asks openstack-management-api what one person may do in Overleaf (GET /v1/areas/latex/access, with a service token): root admins always, anybody else by the auto-approve budgets of the portal that grant LaTeX at once. The rest of the service only knows the Source interface; the HTTP client is the one place that knows the endpoint and its answer.
package osmgt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/httpx"
	"github.com/pfisterer/overleaf-sync/internal/access"
)

// Source answers one person's level from their tokens (canonical, their own user token included). An error means "unknown", never "no": the caller changes nothing then.
type Source interface {
	Access(ctx context.Context, tokens []string) (access.Level, error)
}

// Path is the endpoint of openstack-management-api.
const Path = "/v1/areas/latex/access"

// HTTP asks os-mgt-api with a service token.
type HTTP struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

// NewHTTP returns the client for os-mgt-api at baseURL.
func NewHTTP(baseURL, token string, timeout time.Duration) *HTTP {
	return &HTTP{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, Client: httpx.NewClient(timeout)}
}

// Access calls GET <BaseURL>/v1/areas/latex/access?token=…&token=….
func (h *HTTP) Access(ctx context.Context, tokens []string) (access.Level, error) {
	if h.BaseURL == "" {
		return access.Level{}, errors.New("os-mgt-api: URL not configured")
	}
	if len(tokens) == 0 {
		return access.Level{}, errors.New("os-mgt-api: no tokens to ask with")
	}
	q := url.Values{"token": tokens}
	var body json.RawMessage
	_, err := httpx.Do(ctx, h.Client, httpx.Request{Method: http.MethodGet, URL: h.BaseURL + Path + "?" + q.Encode(), Header: http.Header{"Authorization": {"Bearer " + h.Token}, "Accept": {"application/json"}}, MaxBody: 1 << 16}, &body)
	if err != nil {
		return access.Level{}, fmt.Errorf("os-mgt-api: %w", err)
	}
	return Decode(body)
}

// Decode turns the endpoint's answer, {"access", "compile_seconds", "ai", "storage_mb"}, into a level. An answer without the key access is an error, never a no; with access, compile_seconds must be above 0.
func Decode(body []byte) (access.Level, error) {
	var w struct {
		Access         *bool `json:"access"`
		CompileSeconds int   `json:"compile_seconds"`
		AI             bool  `json:"ai"`
		StorageMB      int   `json:"storage_mb"`
	}
	if err := json.Unmarshal(body, &w); err != nil {
		return access.Level{}, fmt.Errorf("os-mgt-api: unexpected answer: %w", err)
	}
	if w.Access == nil {
		return access.Level{}, errors.New("os-mgt-api: answer holds no key access")
	}
	if !*w.Access {
		return access.Level{}, nil
	}
	if w.CompileSeconds <= 0 {
		return access.Level{}, fmt.Errorf("os-mgt-api: access without compile_seconds (%d)", w.CompileSeconds)
	}
	return access.Level{Access: true, CompileSeconds: w.CompileSeconds, AI: w.AI, StorageMB: max(w.StorageMB, 0)}, nil
}

// Grant is one rule of Static: whoever holds one of Tokens gets the level.
type Grant struct {
	Tokens         []string
	CompileSeconds int
	AI             bool
	StorageMB      int
}

// Static answers from fixed grants, the most generous over those a person matches, for tests.
type Static struct {
	Grants []Grant
	Err    error
}

// Access returns the level or the error.
func (s Static) Access(_ context.Context, tokens []string) (access.Level, error) {
	if s.Err != nil {
		return access.Level{}, s.Err
	}
	set := access.NewTokenSet("", tokens)
	var l access.Level
	for _, g := range s.Grants {
		for _, t := range g.Tokens {
			if set.Has(t) {
				l.Access = true
				l.CompileSeconds = max(l.CompileSeconds, g.CompileSeconds)
				l.AI = l.AI || g.AI
				l.StorageMB = max(l.StorageMB, g.StorageMB)
				break
			}
		}
	}
	return l, nil
}
