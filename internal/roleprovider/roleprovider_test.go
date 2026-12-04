package roleprovider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPTokens(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if r.URL.Path != "/v1/users/a@example.org/tokens" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`["user:a@example.org","group:g","group:g#studierende"]`))
	}))
	defer srv.Close()
	h, err := NewHTTP(srv.URL, "tok", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := h.Tokens(context.Background(), " A@example.org ")
	if err != nil || len(tokens) != 3 {
		t.Fatalf("tokens %v, err %v", tokens, err)
	}
	bad, _ := NewHTTP(srv.URL, "wrong", 5*time.Second)
	if _, err := bad.Tokens(context.Background(), "a@example.org"); err == nil {
		t.Fatal("401 must be an error, not an empty list")
	}

	now := time.Unix(0, 0)
	c := &Cached{Next: h, TTL: time.Minute, Now: func() time.Time { return now }}
	calls = 0
	for range 3 {
		if _, err := c.Tokens(context.Background(), "a@example.org"); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("cache asked %d times", calls)
	}
	now = now.Add(2 * time.Minute)
	_, _ = c.Tokens(context.Background(), "a@example.org")
	c.Forget()
	_, _ = c.Tokens(context.Background(), "a@example.org")
	if calls != 3 {
		t.Fatalf("expired or forgotten entries must be fetched again, calls %d", calls)
	}
}
