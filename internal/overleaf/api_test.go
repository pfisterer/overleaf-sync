package overleaf

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/overleaf/result"
)

func TestAPIAnswers(t *testing.T) {
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		switch r.URL.Path {
		case "/internal/cleanup/projects/aa/delete":
			_, _ = w.Write([]byte(`{"status":"deleted"}`))
		case "/internal/cleanup/projects/bb/delete":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":"active"}`))
		case "/internal/cleanup/users/cc/delete":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"status":"owns_projects"}`))
		case "/internal/cleanup/users/dd/delete":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":"not_found"}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	a := NewAPI(srv.URL, "tok", 5*time.Second)
	ctx := context.Background()
	at := time.Date(2026, 9, 1, 10, 0, 0, 123e6, time.UTC)
	if r, err := a.DeleteProject(ctx, "aa", at); err != nil || r != result.Deleted || gotBody["lastActivity"] != "2026-09-01T10:00:00.123Z" {
		t.Fatalf("%q %v %v", r, err, gotBody)
	}
	if r, err := a.DeleteProject(ctx, "bb", at); err != nil || r != result.Active {
		t.Fatalf("%q %v", r, err)
	}
	if r, err := a.DeleteUser(ctx, "cc"); err != nil || r != result.OwnsProjects {
		t.Fatalf("%q %v", r, err)
	}
	if r, err := a.DeleteUser(ctx, "dd"); err != nil || r != result.NotFound {
		t.Fatalf("%q %v", r, err)
	}
	if err := a.Expire(ctx); err == nil {
		t.Fatal("500 is an error")
	}
	if _, err := NewAPI(srv.URL, "wrong", time.Second).DeleteUser(ctx, "cc"); err == nil {
		t.Fatal("401 is an error")
	}
}
