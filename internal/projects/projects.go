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

// Path is the endpoint of openstack-management-api that lists the active projects of the area latex.
const Path = "/v1/areas/latex/projects"

// HTTP reads the projects from openstack-management-api with a service token.
type HTTP struct {
	BaseURL string
	Token   string
	Client  *http.Client
}

// NewHTTP returns the client for os-mgt-api at baseURL.
func NewHTTP(baseURL, token string, timeout time.Duration) *HTTP {
	return &HTTP{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, Client: httpx.NewClient(timeout)}
}

// ActiveLatexProjects calls GET <BaseURL>/v1/areas/latex/projects.
func (h *HTTP) ActiveLatexProjects(ctx context.Context) ([]access.Project, error) {
	if h.BaseURL == "" {
		return nil, errors.New("os-mgt-api: URL not configured")
	}
	var body json.RawMessage
	_, err := httpx.Do(ctx, h.Client, httpx.Request{Method: http.MethodGet, URL: h.BaseURL + Path, Header: http.Header{"Authorization": {"Bearer " + h.Token}, "Accept": {"application/json"}}, MaxBody: 32 << 20}, &body)
	if err != nil {
		return nil, fmt.Errorf("os-mgt-api: %w", err)
	}
	return Decode(body)
}

// wireProject is one project as the endpoint sends it.
type wireProject struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Status          string   `json:"status"`
	AuthorizedUsers []string `json:"authorized_users"`
	CompileSeconds  *int     `json:"compile_seconds"`
	AI              *int     `json:"ai"`
}

// Decode turns the endpoint's answer, {"projects":[…]}, into projects. The endpoint sends only active projects (status approved or change_pending) and decides that alone: a filter by status here would drop projects whenever the portal names a new status, and an empty list suspends people. A malformed answer, or one without the key projects, is an error, never an empty list: an empty world would read as "nobody has access".
func Decode(body []byte) ([]access.Project, error) {
	var wrapped struct {
		Projects *[]wireProject `json:"projects"`
	}
	if err := json.Unmarshal(body, &wrapped); err != nil {
		return nil, fmt.Errorf("os-mgt-api: unexpected answer: %w", err)
	}
	if wrapped.Projects == nil {
		return nil, errors.New("os-mgt-api: answer holds no key projects")
	}
	out := make([]access.Project, 0, len(*wrapped.Projects))
	for _, w := range *wrapped.Projects {
		p := access.Project{ID: w.ID, Members: w.AuthorizedUsers, CompileSeconds: access.DefaultCompileSeconds, AI: access.DefaultAI}
		if w.CompileSeconds != nil {
			p.CompileSeconds = *w.CompileSeconds
		}
		if w.AI != nil {
			p.AI = *w.AI >= 1
		}
		out = append(out, p)
	}
	return out, nil
}

// File reads the projects from a JSON file in the endpoint's format, for running without os-mgt-api (a dry run before the endpoint exists, tests). It is read on every call, so it can be edited while the service runs.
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
