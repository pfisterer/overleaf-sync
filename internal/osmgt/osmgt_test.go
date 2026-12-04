package osmgt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/access"
)

func TestDecode(t *testing.T) {
	cases := []struct {
		body string
		want access.Level
		err  bool
	}{
		{`{"access":true,"compile_seconds":600,"ai":true}`, access.Level{Access: true, CompileSeconds: 600, AI: true}, false},
		{`{"access":true,"compile_seconds":600,"ai":true,"storage_mb":10240}`, access.Level{Access: true, CompileSeconds: 600, AI: true, StorageMB: 10240}, false},
		{`{"access":true,"compile_seconds":180,"ai":false,"storage_mb":-5}`, access.Level{Access: true, CompileSeconds: 180}, false},
		{`{"access":false,"compile_seconds":0,"ai":false,"storage_mb":0}`, access.Level{}, false},
		{`{"access":true,"compile_seconds":180,"ai":false}`, access.Level{Access: true, CompileSeconds: 180}, false},
		{`{"access":false,"compile_seconds":0,"ai":false}`, access.Level{}, false},
		{`{"access":true,"compile_seconds":0}`, access.Level{}, true},
		{`{}`, access.Level{}, true},
		{`{"projects":[]}`, access.Level{}, true},
		{`not json`, access.Level{}, true},
	}
	for _, c := range cases {
		got, err := Decode([]byte(c.body))
		if (err != nil) != c.err || got != c.want {
			t.Errorf("%s: %+v, %v", c.body, got, err)
		}
	}
}

func TestHTTP(t *testing.T) {
	var gotTokens []string
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotTokens = r.URL.Query()["token"]
		_, _ = w.Write([]byte(`{"access":true,"compile_seconds":300,"ai":false}`))
	}))
	defer srv.Close()
	h := NewHTTP(srv.URL+"/", "secret-token", 5*time.Second)
	l, err := h.Access(context.Background(), []string{"user:a@x.de", "group:kurs#studierende"})
	if err != nil || l != (access.Level{Access: true, CompileSeconds: 300}) {
		t.Fatalf("%+v %v", l, err)
	}
	if gotAuth != "Bearer secret-token" || !slices.Equal(gotTokens, []string{"user:a@x.de", "group:kurs#studierende"}) {
		t.Errorf("auth %q tokens %v", gotAuth, gotTokens)
	}

	// Anything but 200 is unknown, never a no.
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer down.Close()
	if _, err := NewHTTP(down.URL, "x", time.Second).Access(context.Background(), []string{"user:a@x.de"}); err == nil {
		t.Error("401 read as an answer")
	}
	if _, err := NewHTTP("", "x", time.Second).Access(context.Background(), []string{"user:a@x.de"}); err == nil {
		t.Error("no URL accepted")
	}
	if _, err := h.Access(context.Background(), nil); err == nil {
		t.Error("no tokens accepted")
	}
}

func TestStatic(t *testing.T) {
	s := Static{Grants: []Grant{{Tokens: []string{"group:kurs#member"}, CompileSeconds: 120}, {Tokens: []string{"user:a@x.de"}, CompileSeconds: 300, AI: true}, {Tokens: []string{"group:other"}, CompileSeconds: 600}}}
	l, _ := s.Access(context.Background(), []string{"user:a@x.de", "group:kurs"})
	if l != (access.Level{Access: true, CompileSeconds: 300, AI: true}) {
		t.Errorf("%+v", l)
	}
	if l, _ := s.Access(context.Background(), []string{"user:b@x.de"}); l.Access {
		t.Errorf("%+v", l)
	}
}
