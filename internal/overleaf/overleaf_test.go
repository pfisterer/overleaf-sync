package overleaf

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/pfisterer/overleaf-sync/internal/syncer"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestUpdateForSuspend(t *testing.T) {
	oid := bson.NewObjectID()
	now := time.Unix(100, 0)
	filter, update := updateFor(oid, syncer.Change{Suspend: true}, now)
	want := `{"_id":{"$oid":"` + oid.Hex() + `"},"suspended":{"$ne":true},"isAdmin":{"$ne":true}}`
	if got := ext(t, filter); got != want {
		t.Errorf("filter %s, want %s", got, want)
	}
	if got := ext(t, update); got != `{"$set":{"suspended":true,"overleafSync.suspendedAt":{"$date":{"$numberLong":"100000"}}}}` {
		t.Errorf("update %s", got)
	}
}

func TestUpdateForUnsuspendAndLevel(t *testing.T) {
	oid := bson.NewObjectID()
	secs, ai := 300, false
	filter, update := updateFor(oid, syncer.Change{Unsuspend: true, CompileTimeout: &secs, AIEnabled: &ai}, time.Now())
	if got := ext(t, filter); got != `{"_id":{"$oid":"`+oid.Hex()+`"},"suspended":true,"overleafSync.suspendedAt":{"$exists":true}}` {
		t.Errorf("filter %s", got)
	}
	if got := ext(t, update); got != `{"$set":{"features.compileTimeout":{"$numberInt":"300"},"aiFeatures.enabled":false,"suspended":false},"$unset":{"overleafSync":""}}` {
		t.Errorf("update %s", got)
	}
}

func ext(t *testing.T, d bson.D) string {
	t.Helper()
	b, err := bson.MarshalExtJSON(d, true, false)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRelevant(t *testing.T) {
	for _, f := range [][]string{{"suspended"}, {"features.compileTimeout"}, {"features"}, {"aiFeatures.enabled"}, {"email"}, {"isAdmin"}, {"lastLoggedIn", "overleafSync"}} {
		if !Relevant(f) {
			t.Errorf("%v should be relevant", f)
		}
	}
	for _, f := range [][]string{{"lastLoggedIn", "loginCount", "lastLoginIp"}, {"emails.0.confirmedAt"}, {"featuresEpoch"}, nil} {
		if Relevant(f) {
			t.Errorf("%v should not be relevant", f)
		}
	}
}

func TestSessionsClose(t *testing.T) {
	mr := miniredis.RunT(t)
	rc := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	ctx := context.Background()
	uid := "65f0c0ffee0000000000abcd"
	_, _ = mr.SAdd(SessionSetKey(uid), "sess:one", "sess:two")
	_ = mr.Set("sess:one", "{}")
	_ = mr.Set("sess:two", "{}")
	_ = mr.Set("sess:other", "{}")
	sub := rc.Subscribe(ctx, "editor-events")
	defer sub.Close()
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatal(err)
	}
	s := &Sessions{Client: rc}
	n, err := s.Close(ctx, uid, []string{"p1"})
	if err != nil || n != 2 {
		t.Fatalf("n %d, err %v", n, err)
	}
	if mr.Exists("sess:one") || mr.Exists("sess:two") || !mr.Exists("sess:other") || mr.Exists(SessionSetKey(uid)) {
		t.Fatal("wrong keys deleted")
	}
	m, err := sub.ReceiveMessage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ev struct {
		RoomID  string   `json:"room_id"`
		Message string   `json:"message"`
		Payload []string `json:"payload"`
		ID      string   `json:"_id"`
	}
	if err := json.Unmarshal([]byte(m.Payload), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.RoomID != "p1" || ev.Message != "userRemovedFromProject" || len(ev.Payload) != 1 || ev.Payload[0] != uid || ev.ID == "" {
		t.Fatalf("event %+v", ev)
	}
}

func TestSessionsIndividualChannels(t *testing.T) {
	s := &Sessions{IndividualChannels: true}
	ch, _, err := s.editorEvent("p9", "u")
	if err != nil || ch != "editor-events:p9" {
		t.Fatalf("channel %q, err %v", ch, err)
	}
}
