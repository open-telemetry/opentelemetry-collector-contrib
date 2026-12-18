// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver"

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hashicorp/go-version"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.uber.org/zap"
)

// client is an interface that exposes functionality towards a mongo environment
type client interface {
	ListDatabaseNames(ctx context.Context, filters any, opts ...options.Lister[options.ListDatabasesOptions]) ([]string, error)
	ListCollectionNames(ctx context.Context, DBName string) ([]string, error)
	Disconnect(context.Context) error
	GetVersion(context.Context) (*version.Version, error)
	ServerStatus(ctx context.Context, DBName string) (bson.M, error)
	DBStats(ctx context.Context, DBName string) (bson.M, error)
	TopStats(ctx context.Context) (bson.M, error)
	IndexStats(ctx context.Context, DBName, collectionName string) ([]bson.M, error)
	OplogStats(ctx context.Context) (bson.M, error)
	OplogBounds(ctx context.Context) (bson.Timestamp, bson.Timestamp, error)
	// RunCommand accepts any BSON-serializable command (bson.M or bson.D). It runs on the primary
	// unless opts sets another read preference.
	RunCommand(ctx context.Context, db string, command any, opts ...options.Lister[options.RunCmdOptions]) (bson.M, error)
	CurrentOp(ctx context.Context) ([]bson.M, error)
	FindProfileDocs(ctx context.Context, dbName string, sinceTime, upperBound time.Time, maxRows int64) ([]slowQueryEntry, error)
	GetLog(ctx context.Context) (bson.A, error)
}

// mongodbClient is a mongodb metric scraper client
type mongodbClient struct {
	cfg    *Config
	logger *zap.Logger
	*mongo.Client
}

// newClient creates a new client to connect and query mongo for the
// mongodbreceiver
var newClient = func(_ context.Context, config *Config, logger *zap.Logger, secondary bool) (client, error) {
	opts, err := config.ClientOptions(secondary)
	if err != nil {
		return nil, err
	}
	driver, err := mongo.Connect(opts)
	if err != nil {
		return nil, err
	}
	return &mongodbClient{
		cfg:    config,
		logger: logger,
		Client: driver,
	}, nil
}

// RunCommand executes a command against a database. Accepts bson.M or bson.D —
// use bson.D when key ordering matters (e.g. the explain command wrapping a bson.D value).
func (c *mongodbClient) RunCommand(ctx context.Context, database string, command any, opts ...options.Lister[options.RunCmdOptions]) (bson.M, error) {
	db := c.Database(database)
	result := db.RunCommand(ctx, command, opts...)

	var document bson.M
	err := result.Decode(&document)
	return document, err
}

// ServerStatus returns the result of db.runCommand({ serverStatus: 1 })
// more information can be found here: https://docs.mongodb.com/manual/reference/command/serverStatus/
func (c *mongodbClient) ServerStatus(ctx context.Context, database string) (bson.M, error) {
	return c.RunCommand(ctx, database, bson.M{"serverStatus": 1})
}

// DBStats returns the result of db.runCommand({ dbStats: 1 })
// more information can be found here: https://docs.mongodb.com/manual/reference/command/dbStats/
func (c *mongodbClient) DBStats(ctx context.Context, database string) (bson.M, error) {
	return c.RunCommand(ctx, database, bson.M{"dbStats": 1})
}

// TopStats is an admin command that return the result of db.adminCommand({ top: 1 })
// more information can be found here: https://www.mongodb.com/docs/manual/reference/command/top/
func (c *mongodbClient) TopStats(ctx context.Context) (bson.M, error) {
	return c.RunCommand(ctx, "admin", bson.M{"top": 1})
}

// ListCollectionNames returns a list of collection names for a given database
// SetAuthorizedCollections allows a user without the required privilege to run the command ListCollections.
// more information can be found here: https://pkg.go.dev/go.mongodb.org/mongo-driver@v1.9.0/mongo#Database.ListCollectionNames
func (c *mongodbClient) ListCollectionNames(ctx context.Context, database string) ([]string, error) {
	lcOpts := options.ListCollections().SetAuthorizedCollections(true)
	return c.Database(database).ListCollectionNames(ctx, bson.D{}, lcOpts)
}

// IndexStats returns the index stats per collection for a given database
// more information can be found here: https://www.mongodb.com/docs/manual/reference/operator/aggregation/indexStats/
func (c *mongodbClient) IndexStats(ctx context.Context, database, collectionName string) ([]bson.M, error) {
	db := c.Database(database)
	collection := db.Collection(collectionName)
	// Both reads honor ctx, so a server that stops answering cannot hold the scrape, or a shutdown
	// waiting for it, past the scrape's deadline.
	cursor, err := collection.Aggregate(ctx, mongo.Pipeline{bson.D{bson.E{Key: "$indexStats", Value: bson.M{}}}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var indexStats []bson.M
	err = cursor.All(ctx, &indexStats)
	if err != nil {
		return nil, err
	}
	return indexStats, nil
}

const (
	oplogDatabase   = "local"
	oplogCollection = "oplog.rs"
)

// OplogStats returns the storage statistics of the oplog collection
// more information can be found here: https://www.mongodb.com/docs/manual/reference/operator/aggregation/collStats/
func (c *mongodbClient) OplogStats(ctx context.Context) (bson.M, error) {
	collection := c.Database(oplogDatabase).Collection(oplogCollection)
	pipeline := mongo.Pipeline{bson.D{bson.E{Key: "$collStats", Value: bson.M{"storageStats": bson.M{}}}}}
	cursor, err := collection.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	if !cursor.Next(ctx) {
		if err := cursor.Err(); err != nil {
			return nil, err
		}
		return nil, mongo.ErrNoDocuments
	}
	var document bson.M
	if err := cursor.Decode(&document); err != nil {
		return nil, err
	}
	return document, nil
}

// OplogBounds returns the timestamps of the oldest and the newest entry currently retained in
// the oplog. Both are read in natural order, which is insertion order on a capped collection.
func (c *mongodbClient) OplogBounds(ctx context.Context) (bson.Timestamp, bson.Timestamp, error) {
	oldest, err := c.oplogEntryTimestamp(ctx, 1)
	if err != nil {
		return bson.Timestamp{}, bson.Timestamp{}, err
	}
	newest, err := c.oplogEntryTimestamp(ctx, -1)
	if err != nil {
		return bson.Timestamp{}, bson.Timestamp{}, err
	}
	return oldest, newest, nil
}

func (c *mongodbClient) oplogEntryTimestamp(ctx context.Context, order int) (bson.Timestamp, error) {
	opts := options.FindOne().
		SetSort(bson.D{bson.E{Key: "$natural", Value: order}}).
		SetProjection(bson.D{bson.E{Key: "ts", Value: 1}})

	var entry struct {
		Timestamp bson.Timestamp `bson:"ts"`
	}
	if err := c.Database(oplogDatabase).Collection(oplogCollection).FindOne(ctx, bson.D{}, opts).Decode(&entry); err != nil {
		return bson.Timestamp{}, err
	}
	return entry.Timestamp, nil
}

const currentOpNamespaceFilterRegex = `^(?:admin|local)(?:\.|$)`

func currentOpPipeline() mongo.Pipeline {
	return mongo.Pipeline{
		bson.D{
			{Key: "$currentOp", Value: bson.M{
				"allUsers":        true,
				"idleConnections": false,
				"idleCursors":     false,
				"idleSessions":    false,
				"localOps":        true,
			}},
		},
		bson.D{
			{Key: "$match", Value: bson.M{
				"ns": bson.M{
					"$exists": true,
					"$ne":     "",
					"$not":    bson.M{"$regex": currentOpNamespaceFilterRegex},
				},
				"command":          bson.M{"$exists": true},
				"command.hello":    bson.M{"$exists": false},
				"command.ping":     bson.M{"$exists": false},
				"command.isMaster": bson.M{"$exists": false},
			}},
		},
	}
}

// CurrentOp returns the result of
// db.aggregate([{$currentOp: {...}}, {$match: {...}}]).
// More information: https://www.mongodb.com/docs/manual/reference/operator/aggregation/currentOp/
func (c *mongodbClient) CurrentOp(ctx context.Context) ([]bson.M, error) {
	cursor, err := c.Database("admin").Aggregate(ctx, currentOpPipeline())
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var operations []bson.M
	err = cursor.All(ctx, &operations)
	if err != nil {
		return nil, err
	}
	return operations, nil
}

// FindProfileDocs queries system.profile in the given database for docs whose
// `ts` falls in (sinceTime, upperBound], sorts them by `millis` descending
// server-side, and returns at most maxRows documents.
func (c *mongodbClient) FindProfileDocs(ctx context.Context, dbName string, sinceTime, upperBound time.Time, maxRows int64) ([]slowQueryEntry, error) {
	coll := c.Database(dbName).Collection("system.profile")
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: bson.D{
			{Key: "ts", Value: bson.D{
				{Key: "$gt", Value: sinceTime},
				{Key: "$lte", Value: upperBound},
			}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "millis", Value: -1}}}},
		{{Key: "$limit", Value: maxRows}},
	}
	cursor, err := coll.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var docs []slowQueryEntry
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, err
	}
	return docs, nil
}

// GetLog returns the raw log entries from the MongoDB diagnostic ring buffer (getLog "global").
// Returns bson.A directly — each element is a string — avoiding a full []string copy.
// The caller iterates in reverse for early exit on out-of-window entries.
func (c *mongodbClient) GetLog(ctx context.Context) (bson.A, error) {
	result, err := c.RunCommand(ctx, "admin", bson.M{"getLog": "global"})
	if err != nil {
		return nil, err
	}
	raw, ok := result["log"]
	if !ok {
		return nil, nil
	}
	arr, ok := raw.(bson.A)
	if !ok {
		return nil, fmt.Errorf("unexpected log type: %T", raw)
	}
	return arr, nil
}

// GetVersion returns a result of the version of mongo the client is connected to so adjustments in collection protocol can
// be determined
func (c *mongodbClient) GetVersion(ctx context.Context) (*version.Version, error) {
	res, err := c.RunCommand(ctx, "admin", bson.M{"buildInfo": 1})
	if err != nil {
		return nil, fmt.Errorf("unable to get build info: %w", err)
	}

	v, ok := res["version"].(string)
	if !ok {
		return nil, errors.New("unable to parse mongo version from server")
	}

	return version.NewVersion(v)
}
