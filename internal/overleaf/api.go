package overleaf

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/httpx"
	"github.com/pfisterer/overleaf-sync/internal/overleaf/result"
)

// API deletes through Overleaf itself, so its side effects (document updater, docstore, history, files, tags, collaborations) happen the way Overleaf does them: POST /internal/cleanup/… with CLEANUP_API_TOKEN as Bearer.
type API struct {
	url, token string
	http       *http.Client
}

// NewAPI returns the client for Overleaf at baseURL (on the Docker network: http://sharelatex:3000, the API process).
func NewAPI(baseURL, token string, timeout time.Duration) *API {
	return &API{url: strings.TrimRight(strings.TrimSpace(baseURL), "/"), token: token, http: httpx.NewClient(timeout)}
}

// post calls path and returns the status field of the answer; a refusal (404, 409) is a result, not an error.
func (a *API) post(ctx context.Context, path string, body any) (string, error) {
	var out struct {
		Status string `json:"status"`
	}
	_, err := httpx.Do(ctx, a.http, httpx.Request{Method: http.MethodPost, URL: a.url + path, Header: http.Header{"Authorization": {"Bearer " + a.token}}, Body: body}, &out)
	var se *httpx.StatusError
	if errors.As(err, &se) && (se.Status == http.StatusNotFound || se.Status == http.StatusConflict) {
		switch {
		case strings.Contains(se.Body, `"`+result.NotFound+`"`):
			return result.NotFound, nil
		case strings.Contains(se.Body, `"`+result.Active+`"`):
			return result.Active, nil
		case strings.Contains(se.Body, `"`+result.Admin+`"`):
			return result.Admin, nil
		case strings.Contains(se.Body, `"`+result.OwnsProjects+`"`):
			return result.OwnsProjects, nil
		}
	}
	if err != nil {
		return "", err
	}
	return out.Status, nil
}

// DeleteProject soft-deletes project id unless somebody touched it after lastActivity (Active).
func (a *API) DeleteProject(ctx context.Context, id string, lastActivity time.Time) (string, error) {
	return a.post(ctx, "/internal/cleanup/projects/"+id+"/delete", map[string]string{"lastActivity": lastActivity.UTC().Format(time.RFC3339Nano)})
}

// DeleteUser deletes account id unless it is an admin's or owns projects.
func (a *API) DeleteUser(ctx context.Context, id string) (string, error) {
	return a.post(ctx, "/internal/cleanup/users/"+id+"/delete", struct{}{})
}

// Expire removes deleted projects and accounts whose time to be restored has passed, as Overleaf's own cron would.
func (a *API) Expire(ctx context.Context) error {
	_, err := a.post(ctx, "/internal/cleanup/expire", struct{}{})
	return err
}
