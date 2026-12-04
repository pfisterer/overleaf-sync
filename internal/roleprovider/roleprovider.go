// Package roleprovider resolves a person's tokens ("user:…", "group:…", "group:…#relation") through the role provider's GET /v1/users/{email}/tokens, with a resolve token, as openstack-management-api and the notification service do.
package roleprovider

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/httpx"
	roleclient "github.com/pfisterer/role-provider-service/client"
)

// Resolver returns the tokens a person holds. An error means "unknown": unlike os-mgt-api, which falls back to the person's own user token, this service then changes nothing for the person, since a fallback would read as "in no group" and lock them out.
type Resolver interface {
	Tokens(ctx context.Context, email string) ([]string, error)
}

// HTTP asks the role provider.
type HTTP struct {
	client *roleclient.ClientWithResponses
}

// NewHTTP returns the resolver for the role provider at baseURL.
func NewHTTP(baseURL, token string, timeout time.Duration) (*HTTP, error) {
	editor := func(_ context.Context, req *http.Request) error {
		req.Header.Set("Authorization", "Bearer "+token)
		return nil
	}
	c, err := roleclient.NewClientWithResponses(strings.TrimRight(baseURL, "/"), roleclient.WithHTTPClient(httpx.NewClient(timeout)), roleclient.WithRequestEditorFn(editor))
	if err != nil {
		return nil, err
	}
	return &HTTP{client: c}, nil
}

// Tokens calls GET /v1/users/{email}/tokens. Anything but 200 with a list is an error.
func (h *HTTP) Tokens(ctx context.Context, email string) ([]string, error) {
	resp, err := h.client.GetUserTokensWithResponse(ctx, strings.ToLower(strings.TrimSpace(email)))
	if err != nil {
		return nil, fmt.Errorf("role provider: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, fmt.Errorf("role provider: unexpected status %d", resp.StatusCode())
	}
	return *resp.JSON200, nil
}

// Cached keeps each answer for TTL: an account's own changes (this service's writes included) come back through the change stream, and asking the role provider again for each of them would only repeat the same answer. Errors are not cached.
type Cached struct {
	Next Resolver
	TTL  time.Duration
	Now  func() time.Time

	mu      sync.Mutex
	entries map[string]cacheEntry
}

type cacheEntry struct {
	tokens []string
	at     time.Time
}

// Tokens answers from the cache while the entry is fresh.
func (c *Cached) Tokens(ctx context.Context, email string) ([]string, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	key := strings.ToLower(strings.TrimSpace(email))
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && now().Sub(e.at) < c.TTL {
		c.mu.Unlock()
		return e.tokens, nil
	}
	c.mu.Unlock()
	tokens, err := c.Next.Tokens(ctx, key)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]cacheEntry{}
	}
	c.entries[key] = cacheEntry{tokens: tokens, at: now()}
	c.mu.Unlock()
	return tokens, nil
}

// Fresh asks the role provider again, past the cache, and keeps the answer: for a person who has no access by the cached tokens, but may have just joined a group.
func (c *Cached) Fresh(ctx context.Context, email string) ([]string, error) {
	key := strings.ToLower(strings.TrimSpace(email))
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
	return c.Tokens(ctx, key)
}

// Forget empties the cache; a full run starts from fresh answers.
func (c *Cached) Forget() {
	c.mu.Lock()
	c.entries = nil
	c.mu.Unlock()
}

// Static is a resolver from a fixed table, for tests. An address in Errors fails.
type Static struct {
	Table  map[string][]string
	Errors map[string]error
	Err    error
}

// Tokens returns the table's entry.
func (s Static) Tokens(_ context.Context, email string) ([]string, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	if err := s.Errors[email]; err != nil {
		return nil, err
	}
	return s.Table[email], nil
}
