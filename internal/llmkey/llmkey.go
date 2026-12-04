// Package llmkey fetches a person's LLM key for Overleaf from llm-management-api (POST /v1/apps/overleaf/user-key, with the app token), handing on the person's Keycloak ID token from Overleaf's login: llm-management-api gives the key only against a fresh ID token of exactly that person issued to Overleaf's client. Neither the key nor the tokens are ever logged.
package llmkey

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pfisterer/cloud-self-service-golib/httpx"
)

// Result is llm-management-api's answer: the key, or none with the reason (no LLM tokens, unknown to the LLM service), which is a definite answer, not an error.
type Result struct {
	Key    string
	Reason string
}

// Source fetches a person's key; an error means it could not be found out.
type Source interface {
	UserKey(ctx context.Context, email, sub, idToken string) (Result, error)
}

// HTTP asks llm-management-api with the app token.
type HTTP struct {
	URL    string
	Token  string
	Client *http.Client
}

// NewHTTP returns the client for the user-key endpoint at url (the full URL, e.g. https://llm-api…/v1/apps/overleaf/user-key).
func NewHTTP(url, token string, timeout time.Duration) *HTTP {
	return &HTTP{URL: strings.TrimSpace(url), Token: token, Client: httpx.NewClient(timeout)}
}

// UserKey posts {"user", "subject", "id_token"} and returns the key or the reason there is none. An error says only the status and llm-management-api's message, never the tokens.
func (h *HTTP) UserKey(ctx context.Context, email, sub, idToken string) (Result, error) {
	if h.URL == "" || h.Token == "" {
		return Result{}, errors.New("llm-management-api: not configured")
	}
	if idToken == "" {
		return Result{}, errors.New("llm-management-api: no ID token to hand on")
	}
	var out struct {
		Key    string `json:"key"`
		Reason string `json:"reason"`
	}
	body := map[string]string{"user": email, "id_token": idToken}
	if sub != "" {
		body["subject"] = sub
	}
	_, err := httpx.Do(ctx, h.Client, httpx.Request{Method: http.MethodPost, URL: h.URL, Header: http.Header{"Authorization": {"Bearer " + h.Token}, "Accept": {"application/json"}}, Body: body, MaxBody: 1 << 14, ErrBody: 512}, &out)
	if err != nil {
		var se *httpx.StatusError
		if errors.As(err, &se) {
			return Result{}, fmt.Errorf("llm-management-api: HTTP %d: %s", se.Status, strings.TrimSpace(se.Body))
		}
		return Result{}, fmt.Errorf("llm-management-api: %w", err)
	}
	if out.Key == "" {
		reason := out.Reason
		if reason == "" {
			reason = "no key"
		}
		return Result{Reason: reason}, nil
	}
	return Result{Key: out.Key}, nil
}
