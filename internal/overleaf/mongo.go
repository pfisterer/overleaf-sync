// Package overleaf reaches Overleaf's own data: accounts and projects in MongoDB (database sharelatex), and the cleanup API of the Ayakaleaf fork for deleting (api.go). The only writes to Mongo are the cleanup's own state on a project (field overleafSync) and its record of deletions (collection overleafSyncDeletions); per-person settings reach Overleaf with the access hook's answer.
package overleaf

import (
	"context"
	"strings"
	"time"

	"github.com/pfisterer/overleaf-sync/internal/accounts"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Mongo is the account store on Overleaf's database.
type Mongo struct {
	DB *mongo.Database
}

type userDoc struct {
	ID      bson.ObjectID `bson:"_id"`
	Email   string        `bson:"email"`
	IsAdmin bool          `bson:"isAdmin"`
}

var userProjection = bson.D{{Key: "email", Value: 1}, {Key: "isAdmin", Value: 1}}

func (d userDoc) user() accounts.User {
	return accounts.User{ID: d.ID.Hex(), Email: strings.ToLower(strings.TrimSpace(d.Email)), IsAdmin: d.IsAdmin}
}

// Users reads every account.
func (m *Mongo) Users(ctx context.Context) ([]accounts.User, error) {
	cur, err := m.DB.Collection("users").Find(ctx, bson.D{}, options.Find().SetProjection(userProjection))
	if err != nil {
		return nil, err
	}
	var docs []userDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]accounts.User, 0, len(docs))
	for _, d := range docs {
		out = append(out, d.user())
	}
	return out, nil
}

// Collection of what the cleanup deleted: kind (project or user), id, when the warning went out and how the notification service took it, when it was deleted. Ids only, no names or addresses.
const deletionsCollection = "overleafSyncDeletions"

// markField is where the cleanup keeps its state on a project: overleafSync.deletionWarnedAt, deletionDueAt, deletionActivity (the activity the warning was about), deletionKey, deletionNotify (the service's outcome).
const markField = "overleafSync"

type markDoc struct {
	WarnedAt time.Time `bson:"deletionWarnedAt"`
	DueAt    time.Time `bson:"deletionDueAt"`
	Activity time.Time `bson:"deletionActivity"`
	Key      string    `bson:"deletionKey"`
	Notify   string    `bson:"deletionNotify"`
}

type projectDoc struct {
	ID          bson.ObjectID   `bson:"_id"`
	Name        string          `bson:"name"`
	Owner       bson.ObjectID   `bson:"owner_ref"`
	Collabs     []bson.ObjectID `bson:"collaberator_refs"`
	TokenWriter []bson.ObjectID `bson:"tokenAccessReadAndWrite_refs"`
	LastUpdated time.Time       `bson:"lastUpdated"`
	LastOpened  time.Time       `bson:"lastOpened"`
	Mark        *markDoc        `bson:"overleafSync"`
}

var projectProjection = bson.D{{Key: "name", Value: 1}, {Key: "owner_ref", Value: 1}, {Key: "collaberator_refs", Value: 1}, {Key: "tokenAccessReadAndWrite_refs", Value: 1}, {Key: "lastUpdated", Value: 1}, {Key: "lastOpened", Value: 1}, {Key: markField, Value: 1}}

func hexes(ids ...[]bson.ObjectID) []string {
	var out []string
	for _, l := range ids {
		for _, id := range l {
			out = append(out, id.Hex())
		}
	}
	return out
}

// Projects reads every project (trashed and archived ones included: they are in the same collection) with what the cleanup needs.
func (m *Mongo) Projects(ctx context.Context) ([]accounts.Project, error) {
	cur, err := m.DB.Collection("projects").Find(ctx, bson.D{}, options.Find().SetProjection(projectProjection))
	if err != nil {
		return nil, err
	}
	var docs []projectDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]accounts.Project, 0, len(docs))
	for _, d := range docs {
		p := accounts.Project{ID: d.ID.Hex(), Name: d.Name, Created: d.ID.Timestamp().UTC(), LastUpdated: d.LastUpdated, LastOpened: d.LastOpened, Writers: hexes(d.Collabs, d.TokenWriter)}
		if !d.Owner.IsZero() {
			p.OwnerID = d.Owner.Hex()
		}
		if d.Mark != nil && !d.Mark.WarnedAt.IsZero() {
			p.Mark = &accounts.Mark{WarnedAt: d.Mark.WarnedAt, DueAt: d.Mark.DueAt, Activity: d.Mark.Activity, Key: d.Mark.Key, Notify: d.Mark.Notify}
		}
		out = append(out, p)
	}
	return out, nil
}

// OwnedProjects counts per owner the projects they could still get back: in projects (active, archived, trashed) and deleted ones not yet expired (deletedProjects with the project still in it).
func (m *Mongo) OwnedProjects(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	cur, err := m.DB.Collection("projects").Find(ctx, bson.D{}, options.Find().SetProjection(bson.D{{Key: "owner_ref", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var owned []struct {
		Owner bson.ObjectID `bson:"owner_ref"`
	}
	if err := cur.All(ctx, &owned); err != nil {
		return nil, err
	}
	for _, o := range owned {
		out[o.Owner.Hex()]++
	}
	cur, err = m.DB.Collection("deletedProjects").Find(ctx, bson.D{{Key: "project", Value: bson.D{{Key: "$type", Value: "object"}}}}, options.Find().SetProjection(bson.D{{Key: "deleterData.deletedProjectOwnerId", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var deleted []struct {
		Data struct {
			Owner bson.ObjectID `bson:"deletedProjectOwnerId"`
		} `bson:"deleterData"`
	}
	if err := cur.All(ctx, &deleted); err != nil {
		return nil, err
	}
	for _, d := range deleted {
		out[d.Data.Owner.Hex()]++
	}
	return out, nil
}

// SetMark records the warning on project id, only while it is unmarked and nobody touched it after mk.Activity; ok is false when that no longer holds.
func (m *Mongo) SetMark(ctx context.Context, id string, mk accounts.Mark) (bool, error) {
	oid, err := bson.ObjectIDFromHex(id)
	if err != nil {
		return false, err
	}
	filter := bson.D{
		{Key: "_id", Value: oid},
		{Key: markField + ".deletionWarnedAt", Value: bson.D{{Key: "$exists", Value: false}}},
		{Key: "$nor", Value: bson.A{bson.D{{Key: "lastUpdated", Value: bson.D{{Key: "$gt", Value: mk.Activity}}}}, bson.D{{Key: "lastOpened", Value: bson.D{{Key: "$gt", Value: mk.Activity}}}}}},
	}
	set := bson.D{{Key: "$set", Value: bson.D{{Key: markField, Value: markDoc{WarnedAt: mk.WarnedAt, DueAt: mk.DueAt, Activity: mk.Activity, Key: mk.Key, Notify: mk.Notify}}}}}
	r, err := m.DB.Collection("projects").UpdateOne(ctx, filter, set)
	if err != nil {
		return false, err
	}
	return r.MatchedCount == 1, nil
}

// ClearMark removes the cleanup's state from project id (somebody came back).
func (m *Mongo) ClearMark(ctx context.Context, id string) error {
	oid, err := bson.ObjectIDFromHex(id)
	if err != nil {
		return err
	}
	_, err = m.DB.Collection("projects").UpdateOne(ctx, bson.D{{Key: "_id", Value: oid}}, bson.D{{Key: "$unset", Value: bson.D{{Key: markField, Value: ""}}}})
	return err
}

// Record keeps what the cleanup deleted.
func (m *Mongo) Record(ctx context.Context, r accounts.Record) error {
	_, err := m.DB.Collection(deletionsCollection).InsertOne(ctx, r)
	return err
}

// Ping checks that the database answers.
func (m *Mongo) Ping(ctx context.Context) error {
	return m.DB.Client().Ping(ctx, nil)
}

// ProjectTimes reads every project in the collection projects (active, archived and trashed) with only its id and activity times, for the project counts.
func (m *Mongo) ProjectTimes(ctx context.Context) ([]accounts.Project, error) {
	cur, err := m.DB.Collection("projects").Find(ctx, bson.D{}, options.Find().SetProjection(bson.D{{Key: "lastUpdated", Value: 1}, {Key: "lastOpened", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var docs []struct {
		ID          bson.ObjectID `bson:"_id"`
		LastUpdated time.Time     `bson:"lastUpdated"`
		LastOpened  time.Time     `bson:"lastOpened"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]accounts.Project, 0, len(docs))
	for _, d := range docs {
		out = append(out, accounts.Project{ID: d.ID.Hex(), Created: d.ID.Timestamp().UTC(), LastUpdated: d.LastUpdated, LastOpened: d.LastOpened})
	}
	return out, nil
}

// DeletedProjectTimes reads the id and creation time of every deleted project (collection deletedProjects, deleterData.deletedProjectId; it stays after Overleaf expired the project), for the project counts.
func (m *Mongo) DeletedProjectTimes(ctx context.Context) ([]accounts.Project, error) {
	cur, err := m.DB.Collection("deletedProjects").Find(ctx, bson.D{{Key: "deleterData.deletedProjectId", Value: bson.D{{Key: "$type", Value: "objectId"}}}}, options.Find().SetProjection(bson.D{{Key: "deleterData.deletedProjectId", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var docs []struct {
		Data struct {
			ID bson.ObjectID `bson:"deletedProjectId"`
		} `bson:"deleterData"`
	}
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]accounts.Project, 0, len(docs))
	for _, d := range docs {
		out = append(out, accounts.Project{ID: d.Data.ID.Hex(), Created: d.Data.ID.Timestamp().UTC()})
	}
	return out, nil
}
