package accounts

import (
	"context"
	"errors"
	"testing"

	"github.com/pfisterer/overleaf-sync/internal/osmgt"
	"go.uber.org/zap"
)

type store struct {
	users []User
	err   error
}

func (s store) Users(context.Context) ([]User, error) { return s.users, s.err }

type roles map[string][]string

func (r roles) Tokens(_ context.Context, email string) ([]string, error) { return r[email], nil }

func runner(s Store, src osmgt.Source) *Runner {
	return &Runner{Store: s, Access: src, Roles: roles{"b@x.de": {"group:kurs#member"}}, Log: zap.NewNop().Sugar()}
}

func TestFullCountsAccess(t *testing.T) {
	src := osmgt.Static{Grants: []osmgt.Grant{{Tokens: []string{"group:kurs"}, CompileSeconds: 180}}}
	st, err := runner(store{users: []User{{ID: "1", Email: "admin@x.de", IsAdmin: true}, {ID: "2", Email: "b@x.de"}, {ID: "3", Email: "c@x.de"}}}, src).Full(context.Background())
	if err != nil || st != (Stats{Users: 3, Admins: 1, Access: 1, NoAccess: 1}) {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestFullStopsWhenTheSourceIsDown(t *testing.T) {
	users := []User{{ID: "1", Email: "a@x.de"}, {ID: "2", Email: "b@x.de"}, {ID: "3", Email: "c@x.de"}, {ID: "4", Email: "d@x.de"}}
	st, err := runner(store{users: users}, osmgt.Static{Err: errors.New("down")}).Full(context.Background())
	if err == nil || st.Unresolved != 3 {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestFullWithoutAccounts(t *testing.T) {
	if _, err := runner(store{err: errors.New("mongo")}, osmgt.Static{}).Full(context.Background()); err == nil {
		t.Fatal("no error")
	}
}
