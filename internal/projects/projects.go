// Package projects reads the active LaTeX projects of the self-service portal. The rest of the service only knows the Source interface; the HTTP client against openstack-management-api is the one place that knows the endpoint and its answer.
package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/httpx"
	"github.com/pfisterer/overleaf-sync/internal/access"
)

// Source lists every active LaTeX project with its members and resources. An error means "unknown", never "none": the caller changes nothing then.
type Source interface {
	ActiveLatexProjects(ctx context.Context) ([]access.Project, error)
}

// Resource names of the portal's area latex.
const (
	ResourceCompileSeconds = "latex-compile-seconds"
	ResourceAI             = "latex-ai"
)

// HTTP reads the projects from openstack-management-api with a service token.
//
// The endpoint is not fixed yet (the area latex is being built in os-mgt-api in parallel). Path and decoding are therefore kept here and nowhere else; the decoder accepts a JSON array of projects or an object with "projects" or "items", and each project's values either under "resources" (or "limits"/"allocation"), as numbers or as objects with "value", or as top-level fields named like the resources. Adjust Path and wireProject once the endpoint exists.
type HTTP struct {
	BaseURL string
	Path    string
	Token   string
	Client  *http.Client
}

// NewHTTP returns the client for os-mgt-api at baseURL.
func NewHTTP(baseURL, path, token string, timeout time.Duration) *HTTP {
	return &HTTP{BaseURL: strings.TrimRight(baseURL, "/"), Path: path, Token: token, Client: httpx.NewClient(timeout)}
}

// ActiveLatexProjects calls GET <BaseURL><Path>.
func (h *HTTP) ActiveLatexProjects(ctx context.Context) ([]access.Project, error) {
	if h.BaseURL == "" || h.Path == "" {
		return nil, errors.New("os-mgt-api: URL or path of the LaTeX projects not configured")
	}
	var body json.RawMessage
	_, err := httpx.Do(ctx, h.Client, httpx.Request{Method: http.MethodGet, URL: h.BaseURL + h.Path, Header: http.Header{"Authorization": {"Bearer " + h.Token}, "Accept": {"application/json"}}, MaxBody: 32 << 20}, &body)
	if err != nil {
		return nil, fmt.Errorf("os-mgt-api: %w", err)
	}
	return Decode(body)
}

// wireProject is one project as the endpoint is expected to send it; see HTTP.
type wireProject struct {
	ID         string                     `json:"id"`
	Name       string                     `json:"name"`
	Status     string                     `json:"status"`
	Members    []json.RawMessage          `json:"members"`
	Resources  map[string]json.RawMessage `json:"resources"`
	Limits     map[string]json.RawMessage `json:"limits"`
	Allocation map[string]json.RawMessage `json:"allocation"`
	Compile    json.RawMessage            `json:"latex-compile-seconds"`
	AI         json.RawMessage            `json:"latex-ai"`
}

// Decode turns the endpoint's answer into projects. A project whose status is set and is not "active" is left out; a malformed answer is an error, never an empty list.
func Decode(body []byte) ([]access.Project, error) {
	var list []wireProject
	if err := json.Unmarshal(body, &list); err != nil {
		var wrapped struct {
			Projects *[]wireProject `json:"projects"`
			Items    *[]wireProject `json:"items"`
		}
		if err2 := json.Unmarshal(body, &wrapped); err2 != nil {
			return nil, fmt.Errorf("os-mgt-api: unexpected answer: %w", err)
		}
		switch {
		case wrapped.Projects != nil:
			list = *wrapped.Projects
		case wrapped.Items != nil:
			list = *wrapped.Items
		default:
			return nil, errors.New("os-mgt-api: answer holds no project list")
		}
	}
	out := make([]access.Project, 0, len(list))
	for _, w := range list {
		if w.Status != "" && !strings.EqualFold(w.Status, "active") {
			continue
		}
		p := access.Project{ID: w.ID, CompileSeconds: access.DefaultCompileSeconds, AI: access.DefaultAI}
		for _, m := range w.Members {
			tok, err := memberToken(m)
			if err != nil {
				return nil, fmt.Errorf("os-mgt-api: project %s: %w", w.ID, err)
			}
			if tok != "" {
				p.Members = append(p.Members, tok)
			}
		}
		res := w.Resources
		if res == nil {
			res = w.Limits
		}
		if res == nil {
			res = w.Allocation
		}
		compile, ai := res[ResourceCompileSeconds], res[ResourceAI]
		if compile == nil {
			compile = w.Compile
		}
		if ai == nil {
			ai = w.AI
		}
		if compile != nil {
			v, err := number(compile)
			if err != nil {
				return nil, fmt.Errorf("os-mgt-api: project %s, %s: %w", w.ID, ResourceCompileSeconds, err)
			}
			p.CompileSeconds = int(v)
		}
		if ai != nil {
			v, err := number(ai)
			if err != nil {
				return nil, fmt.Errorf("os-mgt-api: project %s, %s: %w", w.ID, ResourceAI, err)
			}
			p.AI = v >= 1
		}
		out = append(out, p)
	}
	return out, nil
}

// memberToken accepts a member as a plain token string or as an object with "token" (the role is irrelevant here: every role counts).
func memberToken(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var o struct {
		Token   string `json:"token"`
		Subject string `json:"subject"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return "", fmt.Errorf("member: %w", err)
	}
	if o.Token != "" {
		return o.Token, nil
	}
	return o.Subject, nil
}

// number reads 5, true/false, or {"value": 5} (also "limit", "amount").
func number(raw json.RawMessage) (float64, error) {
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		if b {
			return 1, nil
		}
		return 0, nil
	}
	var o struct {
		Value  *float64 `json:"value"`
		Limit  *float64 `json:"limit"`
		Amount *float64 `json:"amount"`
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		return 0, err
	}
	for _, v := range []*float64{o.Value, o.Limit, o.Amount} {
		if v != nil {
			return *v, nil
		}
	}
	return 0, errors.New("no value")
}

// File reads the projects from a JSON file in the same format, for running without os-mgt-api (tests, a dry run before the endpoint exists). It is read on every call, so it can be edited while the service runs.
type File struct {
	Path string
}

// ActiveLatexProjects reads the file.
func (f File) ActiveLatexProjects(context.Context) ([]access.Project, error) {
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, err
	}
	return Decode(b)
}

// Static is a fixed list, for tests.
type Static struct {
	Projects []access.Project
	Err      error
}

// ActiveLatexProjects returns the list or the error.
func (s Static) ActiveLatexProjects(context.Context) ([]access.Project, error) {
	return s.Projects, s.Err
}
