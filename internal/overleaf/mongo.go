// Package overleaf reads Overleaf's own data: the accounts in MongoDB (collection users of the database sharelatex). Since 0.4.0 nothing is written: per-person settings reach Overleaf with the access hook's answer.
package overleaf

import (
	"context"
	"strings"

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
