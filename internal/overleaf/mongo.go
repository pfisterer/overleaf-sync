// Package overleaf reads and writes Overleaf's own data: the accounts in MongoDB (collection users of the database sharelatex), their sessions in Redis, and the pub/sub channel that disconnects open editors. It writes exactly the fields Overleaf itself evaluates, so Overleaf needs no patch.
package overleaf

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/syncer"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Field this service keeps on an account it suspended, so that it lifts only its own suspensions. Overleaf's mongoose model does not know it and leaves it alone (a save writes only modified paths).
const syncField = "overleafSync"

// Audit log operations as Overleaf's UserUpdater writes them; info.script marks an entry without an initiating admin, which UserAuditLogHandler allows for account-suspension.
const (
	opSuspend   = "account-suspension"
	opUnsuspend = "account-suspension-lifted"
)

// Membership fields of a project (CollaboratorsGetter), the owner included.
var projectRefs = []string{"owner_ref", "collaberator_refs", "readOnly_refs", "reviewer_refs", "tokenAccessReadAndWrite_refs", "tokenAccessReadOnly_refs"}

// Mongo is the account store on Overleaf's database.
type Mongo struct {
	DB  *mongo.Database
	Now func() time.Time
}

type userDoc struct {
	ID        bson.ObjectID `bson:"_id"`
	Email     string        `bson:"email"`
	IsAdmin   bool          `bson:"isAdmin"`
	Suspended bool          `bson:"suspended"`
	Features  struct {
		CompileTimeout int `bson:"compileTimeout"`
	} `bson:"features"`
	AIFeatures struct {
		Enabled *bool `bson:"enabled"`
	} `bson:"aiFeatures"`
	Sync struct {
		SuspendedAt *time.Time `bson:"suspendedAt"`
	} `bson:"overleafSync"`
}

var userProjection = bson.D{{Key: "email", Value: 1}, {Key: "isAdmin", Value: 1}, {Key: "suspended", Value: 1}, {Key: "features.compileTimeout", Value: 1}, {Key: "aiFeatures.enabled", Value: 1}, {Key: syncField, Value: 1}}

func (d userDoc) user() syncer.User {
	return syncer.User{
		ID:              d.ID.Hex(),
		Email:           strings.ToLower(strings.TrimSpace(d.Email)),
		IsAdmin:         d.IsAdmin,
		Suspended:       d.Suspended,
		SuspendedBySync: d.Sync.SuspendedAt != nil,
		CompileTimeout:  d.Features.CompileTimeout,
		AIEnabled:       d.AIFeatures.Enabled == nil || *d.AIFeatures.Enabled,
	}
}

func (m *Mongo) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Users reads every account.
func (m *Mongo) Users(ctx context.Context) ([]syncer.User, error) {
	cur, err := m.DB.Collection("users").Find(ctx, bson.D{}, options.Find().SetProjection(userProjection))
	if err != nil {
		return nil, err
	}
	var docs []userDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]syncer.User, 0, len(docs))
	for _, d := range docs {
		out = append(out, d.user())
	}
	return out, nil
}

// User reads one account by its hex id.
func (m *Mongo) User(ctx context.Context, id string) (syncer.User, bool, error) {
	oid, err := bson.ObjectIDFromHex(id)
	if err != nil {
		return syncer.User{}, false, err
	}
	var d userDoc
	err = m.DB.Collection("users").FindOne(ctx, bson.D{{Key: "_id", Value: oid}}, options.FindOne().SetProjection(userProjection)).Decode(&d)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return syncer.User{}, false, nil
	}
	if err != nil {
		return syncer.User{}, false, err
	}
	return d.user(), true, nil
}

// Filter and update of one change, separate from Apply for the tests.
func updateFor(oid bson.ObjectID, c syncer.Change, now time.Time) (filter, update bson.D) {
	filter = bson.D{{Key: "_id", Value: oid}}
	set := bson.D{}
	if c.CompileTimeout != nil {
		set = append(set, bson.E{Key: "features.compileTimeout", Value: *c.CompileTimeout})
	}
	if c.AIEnabled != nil {
		set = append(set, bson.E{Key: "aiFeatures.enabled", Value: *c.AIEnabled})
	}
	update = bson.D{}
	switch {
	case c.Suspend:
		// Only an active account that is not an admin: the decision was made on a snapshot, an admin flag set since must still win.
		filter = append(filter, bson.E{Key: "suspended", Value: bson.D{{Key: "$ne", Value: true}}}, bson.E{Key: "isAdmin", Value: bson.D{{Key: "$ne", Value: true}}})
		set = append(set, bson.E{Key: "suspended", Value: true}, bson.E{Key: syncField + ".suspendedAt", Value: now})
	case c.Unsuspend:
		// Only a suspension this service set: one an admin set by hand stays.
		filter = append(filter, bson.E{Key: "suspended", Value: true}, bson.E{Key: syncField + ".suspendedAt", Value: bson.D{{Key: "$exists", Value: true}}})
		set = append(set, bson.E{Key: "suspended", Value: false})
		update = append(update, bson.E{Key: "$unset", Value: bson.D{{Key: syncField, Value: ""}}})
	}
	if len(set) > 0 {
		update = append(bson.D{{Key: "$set", Value: set}}, update...)
	}
	return filter, update
}

// Apply writes one change and, for a suspension or its lifting, the entry in the account's audit log that Overleaf's admin page shows.
func (m *Mongo) Apply(ctx context.Context, u syncer.User, c syncer.Change) (bool, error) {
	oid, err := bson.ObjectIDFromHex(u.ID)
	if err != nil {
		return false, err
	}
	if c.Empty() {
		return false, nil
	}
	now := m.now()
	filter, update := updateFor(oid, c, now)
	res, err := m.DB.Collection("users").UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	if res.MatchedCount == 0 {
		return false, nil
	}
	op := ""
	switch {
	case c.Suspend:
		op = opSuspend
	case c.Unsuspend:
		op = opUnsuspend
	}
	if op != "" {
		entry := bson.D{{Key: "userId", Value: oid}, {Key: "operation", Value: op}, {Key: "info", Value: bson.D{{Key: "script", Value: true}, {Key: "source", Value: "overleaf-sync"}}}, {Key: "timestamp", Value: now}}
		if _, err := m.DB.Collection("userAuditLogEntries").InsertOne(ctx, entry); err != nil {
			return true, fmt.Errorf("account changed, audit log entry not written: %w", err)
		}
	}
	return true, nil
}

// ProjectsOf lists the projects the account owns or is a member of.
func (m *Mongo) ProjectsOf(ctx context.Context, id string) ([]string, error) {
	oid, err := bson.ObjectIDFromHex(id)
	if err != nil {
		return nil, err
	}
	or := bson.A{}
	for _, f := range projectRefs {
		or = append(or, bson.D{{Key: f, Value: oid}})
	}
	cur, err := m.DB.Collection("projects").Find(ctx, bson.D{{Key: "$or", Value: or}}, options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var docs []struct {
		ID bson.ObjectID `bson:"_id"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(docs))
	for _, d := range docs {
		out = append(out, d.ID.Hex())
	}
	return out, nil
}

// Fields whose change can change the decision or undo what this service wrote. Logins (lastLoggedIn, loginCount, …) change none of them and are ignored.
var relevantPrefixes = []string{"email", "isAdmin", "suspended", "features", "aiFeatures", syncField}

// Relevant reports whether an update touching these fields concerns this service.
func Relevant(fields []string) bool {
	for _, f := range fields {
		for _, p := range relevantPrefixes {
			if f == p || strings.HasPrefix(f, p+".") {
				return true
			}
		}
	}
	return false
}

// Watch follows the change stream of users and calls fn with the id of every account that was created, replaced or changed in a relevant field. It returns when the stream ends (an error, or ctx); the caller restarts it, and the next full run covers what happened in between.
func (m *Mongo) Watch(ctx context.Context, fn func(id string)) error {
	pipeline := mongo.Pipeline{{{Key: "$match", Value: bson.D{{Key: "operationType", Value: bson.D{{Key: "$in", Value: bson.A{"insert", "update", "replace"}}}}}}}}
	cs, err := m.DB.Collection("users").Watch(ctx, pipeline)
	if err != nil {
		return err
	}
	defer cs.Close(context.WithoutCancel(ctx))
	for cs.Next(ctx) {
		var ev struct {
			OperationType string `bson:"operationType"`
			DocumentKey   struct {
				ID bson.ObjectID `bson:"_id"`
			} `bson:"documentKey"`
			UpdateDescription struct {
				UpdatedFields bson.M   `bson:"updatedFields"`
				RemovedFields []string `bson:"removedFields"`
			} `bson:"updateDescription"`
		}
		if err := cs.Decode(&ev); err != nil {
			return err
		}
		if ev.OperationType == "update" {
			fields := append([]string{}, ev.UpdateDescription.RemovedFields...)
			for k := range ev.UpdateDescription.UpdatedFields {
				fields = append(fields, k)
			}
			if !Relevant(fields) {
				continue
			}
		}
		fn(ev.DocumentKey.ID.Hex())
	}
	return cs.Err()
}
