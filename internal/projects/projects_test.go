package projects

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

const sample = `{"projects":[
 {"id":"p1","name":"Thesis","status":"approved","termination_date":null,"authorized_users":["user:a@example.org","group:kurs-1#studierende"],"compile_seconds":300,"ai":0},
 {"id":"p2","name":"Defaults","status":"change_pending","authorized_users":["group:g"]},
 {"id":"p3","name":"Ending","status":"approved","termination_date":"2027-01-31","authorized_users":["user:b@example.org"],"compile_seconds":900,"ai":1}
]}`

func TestDecode(t *testing.T) {
	ps, err := Decode([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 3 {
		t.Fatalf("got %d projects, want all 3: the endpoint selects, not the client", len(ps))
	}
	if ps[0].CompileSeconds != 300 || ps[0].AI || len(ps[0].Members) != 2 {
		t.Errorf("p1 = %+v", ps[0])
	}
	if ps[1].CompileSeconds != 180 || !ps[1].AI {
		t.Errorf("p2 should carry the defaults, got %+v", ps[1])
	}
}

func TestDecodeRefusesWhatIsNotAList(t *testing.T) {
	for _, body := range []string{`{}`, `[]`, `{"items":[]}`, `not json`, `{"projects":null}`} {
		if _, err := Decode([]byte(body)); err == nil {
			t.Errorf("Decode(%s) gave no error; an unknown answer must not read as no projects", body)
		}
	}
	if ps, err := Decode([]byte(`{"projects":[]}`)); err != nil || len(ps) != 0 {
		t.Errorf("an empty list is a valid answer, got %v, %v", ps, err)
	}
}

func TestHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(sample))
	}))
	defer srv.Close()
	ps, err := NewHTTP(srv.URL+"/", "tok", 5*time.Second).ActiveLatexProjects(context.Background())
	if err != nil || len(ps) != 3 {
		t.Fatalf("got %v, %v", ps, err)
	}
	if _, err := NewHTTP(srv.URL, "wrong", 5*time.Second).ActiveLatexProjects(context.Background()); err == nil {
		t.Fatal("401 must be an error")
	}
}
