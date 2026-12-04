package overleaf

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"github.com/redis/go-redis/v9"
)

// Sessions ends a suspended account's web sessions and open editors, the way Overleaf does when an admin suspends someone: the login check alone does not end a session that already exists.
type Sessions struct {
	Client *redis.Client
	// IndividualChannels mirrors Overleaf's PUBLISH_ON_INDIVIDUAL_CHANNELS: editor events go to editor-events:<project> instead of editor-events.
	IndividualChannels bool

	prefix string
	count  atomic.Uint64
}

// SessionSetKey is the set of an account's session keys (UserSessionsRedis.sessionSetKey); its members are "sess:<id>", the keys of express-session.
func SessionSetKey(userID string) string {
	return "UserSessions:{" + userID + "}"
}

// editorEvent is the message EditorRealTimeController.emitToRoom publishes; real-time disconnects every client of the user named in payload on userRemovedFromProject.
func (s *Sessions) editorEvent(projectID, userID string) (channel string, blob []byte, err error) {
	if s.prefix == "" {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		s.prefix = "overleaf-sync:" + hex.EncodeToString(b)
	}
	channel = "editor-events"
	if s.IndividualChannels {
		channel += ":" + projectID
	}
	blob, err = json.Marshal(map[string]any{"room_id": projectID, "message": "userRemovedFromProject", "payload": []string{userID}, "_id": fmt.Sprintf("%s-%d", s.prefix, s.count.Add(1))})
	return channel, blob, err
}

// Close deletes the sessions (as UserSessionsManager.removeSessionsFromRedis does) and disconnects the editors in projectIDs (as the admin panel's disableUser does).
func (s *Sessions) Close(ctx context.Context, userID string, projectIDs []string) (int, error) {
	setKey := SessionSetKey(userID)
	keys, err := s.Client.SMembers(ctx, setKey).Result()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, k := range keys {
		if err := s.Client.Del(ctx, k).Err(); err != nil {
			return n, err
		}
		n++
	}
	if len(keys) > 0 {
		members := make([]any, len(keys))
		for i, k := range keys {
			members[i] = k
		}
		if err := s.Client.SRem(ctx, setKey, members...).Err(); err != nil {
			return n, err
		}
	}
	for _, p := range projectIDs {
		channel, blob, err := s.editorEvent(p, userID)
		if err != nil {
			return n, err
		}
		if err := s.Client.Publish(ctx, channel, blob).Err(); err != nil {
			return n, err
		}
	}
	return n, nil
}
