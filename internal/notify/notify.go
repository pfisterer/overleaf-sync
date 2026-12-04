// Package notify posts events to the notification service of the platform (pfisterer/notifications: POST /v1/events with a service token, answered 202 with accepted, duplicate, resolved or nothing_to_resolve). Unlike os-mgt-api's queue it sends synchronously: the cleanup acts on an event only once the service has taken it.
package notify

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/httpx"
)

// Source names this service in every event.
const Source = "overleaf-sync"

// TypeDeletionPending is the one warning before an inactive Overleaf project is deleted; the notification service treats it as mandatory (no unsubscribe, always at once, no reminders).
const TypeDeletionPending = "overleaf.project.deletion_pending"

// Recipient is one person by mail address.
type Recipient struct {
	User string `json:"user"`
}

// Object is what an event is about; URL is the button in the mail.
type Object struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	URL  string `json:"url,omitempty"`
}

// Event is the body of POST /v1/events.
type Event struct {
	Source     string         `json:"source"`
	Type       string         `json:"type"`
	Key        string         `json:"key"`
	Class      string         `json:"class,omitempty"`
	Resolve    bool           `json:"resolve,omitempty"`
	Recipients []Recipient    `json:"recipients,omitempty"`
	Due        *time.Time     `json:"due,omitempty"`
	Object     *Object        `json:"object,omitempty"`
	Data       map[string]any `json:"data,omitempty"`
}

// Outcomes of a posted event.
const (
	Accepted         = "accepted"
	Duplicate        = "duplicate"
	Resolved         = "resolved"
	NothingToResolve = "nothing_to_resolve"
)

// Taken says whether the service holds the event: newly accepted, or a duplicate of one it already holds under the same key.
func Taken(outcome string) bool { return outcome == Accepted || outcome == Duplicate }

// Sender posts events.
type Sender interface {
	// Send posts ev and returns the service's outcome; an error when it did not answer 202.
	Send(ctx context.Context, ev Event) (string, error)
	// Healthy checks that the service answers (GET /healthz).
	Healthy(ctx context.Context) error
}

// Client is the HTTP Sender.
type Client struct {
	url, token string
	http       *http.Client
}

// New returns a client for the service at baseURL with token.
func New(baseURL, token string, timeout time.Duration) *Client {
	return &Client{url: strings.TrimRight(strings.TrimSpace(baseURL), "/"), token: token, http: httpx.NewClient(timeout)}
}

func (c *Client) Send(ctx context.Context, ev Event) (string, error) {
	if ev.Source == "" {
		ev.Source = Source
	}
	var out struct {
		Status string `json:"status"`
	}
	status, err := httpx.Do(ctx, c.http, httpx.Request{Method: http.MethodPost, URL: c.url + "/v1/events", Header: http.Header{"Authorization": {"Bearer " + c.token}}, Body: ev}, &out)
	if err != nil {
		return "", err
	}
	if status != http.StatusAccepted || out.Status == "" {
		return "", errors.New("notification service: unexpected answer")
	}
	return out.Status, nil
}

func (c *Client) Healthy(ctx context.Context) error {
	_, err := httpx.Do(ctx, c.http, httpx.Request{Method: http.MethodGet, URL: c.url + "/healthz"}, nil)
	return err
}
