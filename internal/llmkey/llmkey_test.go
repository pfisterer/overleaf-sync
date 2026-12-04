package llmkey

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const appToken = "app-token-0123456789abcdef0123456789abcdef"

func TestUserKey(t *testing.T) {
	var got map[string]string
	status, answer := http.StatusOK, `{"key":"sk-app-1","llm_project":"t-1"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+appToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		got = nil
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	c := NewHTTP(srv.URL, appToken, 5*time.Second)
	ctx := context.Background()

	r, err := c.UserKey(ctx, "member@example.org", "s-1", "id.token.sig")
	if err != nil || r.Key != "sk-app-1" {
		t.Fatalf("%+v %v", r, err)
	}
	if got["user"] != "member@example.org" || got["subject"] != "s-1" || got["id_token"] != "id.token.sig" {
		t.Fatalf("request = %v", got)
	}

	answer = `{"key":"","reason":"no project with LLM tokens"}`
	if r, err := c.UserKey(ctx, "none@example.org", "", "id.token.sig"); err != nil || r.Key != "" || r.Reason != "no project with LLM tokens" {
		t.Fatalf("no key: %+v %v", r, err)
	}
	if _, ok := got["subject"]; ok {
		t.Fatalf("an empty sub is left out: %v", got)
	}

	status, answer = http.StatusUnauthorized, `{"error":"id_token ist ungültig oder abgelaufen.","code":"unauthenticated"}`
	_, err = c.UserKey(ctx, "member@example.org", "s-1", "secret.id.token")
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("401: %v", err)
	}
	if strings.Contains(err.Error(), "secret.id.token") || strings.Contains(err.Error(), appToken) {
		t.Fatalf("the error names a token: %v", err)
	}

	if _, err := c.UserKey(ctx, "member@example.org", "s-1", ""); err == nil {
		t.Fatal("without an ID token nothing is asked")
	}
	if _, err := NewHTTP("", "", time.Second).UserKey(ctx, "member@example.org", "s-1", "x"); err == nil {
		t.Fatal("not configured")
	}
}
