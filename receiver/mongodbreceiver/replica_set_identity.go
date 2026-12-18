// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver"

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.uber.org/zap"
)

// replicaSetIdentity places a server in its replica set: what the members of one replica set
// share, and the server's own name in it. Every field is empty for a server that is not in a
// replica set, such as a standalone mongod or a mongos.
type replicaSetIdentity struct {
	// name is the replica set's name. Unrelated replica sets often share one, such as rs0.
	name string
	// id is the replica set's unique ID, as a hex string, or empty when it was not read. MongoDB
	// generates it when the replica set is initiated and never changes it.
	id string
	// member is the server's name in the replica set configuration, as host:port. The primary
	// reports each member's replication lag under this name.
	member string
}

// replicaSetIdentity returns the replica set identity of the server that serverStatus describes.
// The name and member name come from serverStatus itself, which every scrape already reads, so
// a scraper set up by hand for one member reports them as well as one created by discovery. c
// is a client connected to that server, used to read the ID when readID is set.
func (s *mongodbScraper) replicaSetIdentity(ctx context.Context, c client, serverStatus bson.M, readID bool) replicaSetIdentity {
	repl, _ := lookup(serverStatus, "repl")
	rs := replicaSetIdentity{
		name:   getValue[string](repl, "setName"),
		member: getValue[string](repl, "me"),
	}
	if rs.name != "" && readID {
		rs.id = s.replicaSetID.get(ctx, c, rs.name, s.logger)
	}
	return rs
}

// A failed read of the replica set ID is retried at the next scrape, as a first failure is often
// transient, and then after a delay that doubles from replicaSetIDFirstRetryDelay up to
// replicaSetIDMaxRetryDelay. A read that keeps failing, for example where replSetGetConfig is not
// allowed, then costs one command every replicaSetIDMaxRetryDelay rather than one at every scrape.
const (
	replicaSetIDFirstRetryDelay = time.Minute
	replicaSetIDMaxRetryDelay   = 15 * time.Minute
)

// replicaSetIDCache keeps the ID of the replica set a scraper's server is in. The ID never
// changes, so once read it is kept, and it is read again only if the server reports another
// replica set.
type replicaSetIDCache struct {
	mu   sync.Mutex
	name string // the replica set id belongs to
	id   string
	// failures counts the reads that failed in a row, and retryAt is when the next read is due.
	failures int
	retryAt  time.Time
	// warned records that a failure to read the ID was logged at warn level.
	warned bool
	// now is time.Now, replaced in tests.
	now func() time.Time
}

// get returns the ID of replica set setName, reading it through c when it is not cached and a
// read is due. A read that fails leaves the ID unset rather than failing the scrape, as the
// server's data is still complete without it.
func (r *replicaSetIDCache) get(ctx context.Context, c client, setName string, logger *zap.Logger) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.name != setName {
		// Another replica set: its ID is read at once, whatever happened to the previous one's.
		r.name, r.id, r.failures, r.retryAt = setName, "", 0, time.Time{}
	}
	if r.id != "" {
		return r.id
	}
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	if now.Before(r.retryAt) {
		return ""
	}
	id, err := readReplicaSetID(ctx, c)
	if err != nil {
		r.failures++
		if r.failures > 1 {
			r.retryAt = now.Add(min(replicaSetIDFirstRetryDelay<<min(r.failures-2, 4), replicaSetIDMaxRetryDelay))
		}
		msg := "Failed to read the replica set ID; the mongodb.replica_set.id resource attribute is not set until it can be read"
		if r.warned {
			logger.Debug(msg, zap.Error(err), zap.Time("retry_at", r.retryAt))
		} else {
			r.warned = true
			logger.Warn(msg, zap.Error(err))
		}
		return ""
	}
	r.id, r.failures, r.retryAt = id, 0, time.Time{}
	return id
}

// readReplicaSetID reads the ID from the replica set configuration. Unlike the name, the ID is
// generated when the replica set is initiated, so it tells apart replica sets that share a name.
func readReplicaSetID(ctx context.Context, c client) (string, error) {
	result, err := c.RunCommand(ctx, adminDatabase, bson.M{"replSetGetConfig": 1})
	if err != nil {
		return "", fmt.Errorf("failed to run replSetGetConfig: %w", err)
	}
	config, _ := lookup(result, "config")
	settings, _ := lookup(config, "settings")
	if id, ok := getValue[any](settings, "replicaSetId").(bson.ObjectID); ok && !id.IsZero() {
		return id.Hex(), nil
	}
	return "", errors.New("the replica set configuration has no settings.replicaSetId")
}
