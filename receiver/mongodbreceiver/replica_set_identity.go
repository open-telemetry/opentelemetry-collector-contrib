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

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbreceiver/internal/metadata"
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
	// member is the server's name in the replica set, as host:port, as it reports it to the
	// client: its name in the replica set configuration, or its name under the replica set horizon
	// the client connects through. Without horizons, the primary reports each member's replication
	// lag under this name.
	member string
}

// replicaSetIdentity returns the replica set identity of the server that serverStatus describes.
// The name and member name come from serverStatus itself, which every scrape already reads, so
// a scraper set up by hand for one member reports them as well as one created by discovery. c
// is a client connected to that server, used to read the ID when readID is set (see readsReplicaSetID).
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

// readsReplicaSetID reports whether the mongodb.replica_set.id resource attribute needs the ID
// read from the server: it is enabled, and no override_value replaces what would be read.
func readsReplicaSetID(cfg metadata.MongodbReplicaSetIDResourceAttributeConfig) bool {
	return cfg.Enabled && cfg.OverrideValue == nil
}

// A failed read of the replica set ID is retried at the next scrape, as a first failure is often
// transient, and then after a delay that doubles from replicaSetIDFirstRetryDelay up to
// replicaSetIDMaxRetryDelay. A read that keeps failing, for example where replSetGetConfig is not
// allowed, then costs one command every replicaSetIDMaxRetryDelay rather than one at every scrape.
// A read gives up after replicaSetIDReadTimeout, so that a server slow to answer it holds up the
// scrape only that long. An ID that was read is read again every replicaSetIDRefreshInterval.
const (
	replicaSetIDFirstRetryDelay = time.Minute
	replicaSetIDMaxRetryDelay   = 15 * time.Minute
	replicaSetIDReadTimeout     = 2 * time.Second
	replicaSetIDRefreshInterval = 10 * time.Minute
)

// replicaSetIDCache keeps the ID of the replica set a scraper's server is in. The ID stays the
// same for the life of the replica set, so once read it is kept. It is read again at once if the
// server reports another replica set, and every replicaSetIDRefreshInterval, as a replica set
// created again under the same name, for example at the same addresses, gets a new ID. It is safe
// for concurrent use: one read runs at a time, and other callers wait for it within their own
// context.
type replicaSetIDCache struct {
	mu   sync.Mutex
	name string // the replica set id belongs to
	id   string
	// readAt is when id was read.
	readAt time.Time
	// reading is closed when the read in progress ends, and nil when none is. readingFor is the
	// replica set that read is for.
	reading    chan struct{}
	readingFor string
	// failures counts the reads that failed in a row, and retryAt is when the next read is due.
	failures int
	retryAt  time.Time
	// warned records that a failure to read the ID was logged at warn level.
	warned bool
	// now is time.Now, and readTimeout replicaSetIDReadTimeout, both replaced in tests. onWait,
	// when set, runs as a caller starts to wait for the read in progress; it is set in tests.
	now         func() time.Time
	readTimeout time.Duration
	onWait      func()
}

func (r *replicaSetIDCache) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// get returns the ID of replica set setName: the cached one, read through c first when none is
// cached or the cached one is due to be read again. While another caller reads it, get waits for
// that read, or returns the cached ID, if any, once ctx ends. A read that fails, or gives up after
// replicaSetIDReadTimeout or when the scrape's deadline ends, keeps the cached ID, or leaves the ID
// unset, rather than failing the scrape, as the server's data is still complete without it.
func (r *replicaSetIDCache) get(ctx context.Context, c client, setName string, logger *zap.Logger) string {
	for {
		r.mu.Lock()
		if r.name != setName {
			// Another replica set: its ID is read at once, whatever happened to the previous one's.
			r.name, r.id, r.readAt, r.failures, r.retryAt = setName, "", time.Time{}, 0, time.Time{}
		}
		if reading := r.reading; reading != nil {
			cached, forThisSet := r.id, r.readingFor == setName
			r.mu.Unlock()
			if r.onWait != nil {
				r.onWait()
			}
			select {
			case <-reading:
			case <-ctx.Done():
				return cached
			}
			if !forThisSet {
				continue // that read was for another replica set: read this one's ID now
			}
			r.mu.Lock()
			id := r.id
			if r.name != setName {
				id = ""
			}
			r.mu.Unlock()
			return id
		}
		return r.read(ctx, c, setName, logger)
	}
}

// read reads the ID of replica set setName when a read is due, with r.mu held, which it releases.
func (r *replicaSetIDCache) read(ctx context.Context, c client, setName string, logger *zap.Logger) string {
	now := r.clock()
	due := r.id == "" || !now.Before(r.readAt.Add(replicaSetIDRefreshInterval))
	if !due || now.Before(r.retryAt) || ctx.Err() != nil {
		defer r.mu.Unlock()
		return r.id
	}
	reading := make(chan struct{})
	r.reading, r.readingFor = reading, setName
	r.mu.Unlock()

	timeout := r.readTimeout
	if timeout <= 0 {
		timeout = replicaSetIDReadTimeout
	}
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	id, err := readReplicaSetID(readCtx, c)
	cancel()

	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(reading)
	r.reading, r.readingFor = nil, ""
	if r.name != setName {
		// The server reported another replica set while this one's ID was read.
		return id
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			// The scrape was canceled during the read, for example at shutdown, which says
			// nothing about the server. A scrape whose deadline ended during the read is a
			// failed read like any other, so a server always too slow to answer backs off.
			return r.id
		}
		r.failures++
		if r.failures > 1 {
			r.retryAt = now.Add(min(replicaSetIDFirstRetryDelay<<min(r.failures-2, 4), replicaSetIDMaxRetryDelay))
		}
		msg := "Failed to read the replica set ID; the mongodb.replica_set.id resource attribute is not set until it can be read"
		if r.id != "" {
			msg = "Failed to read the replica set ID again; the ID read before is kept until it can be read"
		}
		if r.warned {
			logger.Debug(msg, zap.Error(err), zap.Time("retry_at", r.retryAt))
		} else {
			r.warned = true
			logger.Warn(msg, zap.Error(err))
		}
		return r.id
	}
	if r.id != "" && r.id != id {
		logger.Info("The replica set ID changed, as the replica set was created again; the new ID is reported",
			zap.String("replica_set", setName), zap.String("previous_id", r.id), zap.String("id", id))
	}
	r.id, r.readAt, r.failures, r.retryAt = id, now, 0, time.Time{}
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
