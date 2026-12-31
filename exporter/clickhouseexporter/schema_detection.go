// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouseexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/clickhouseexporter"

import (
	"errors"
	"fmt"
	"sync"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// schemaRetry repeats a schema detection that failed in start, before the next insert.
// The zero value has nothing to repeat.
type schemaRetry struct {
	mu      sync.Mutex
	pending bool
}

// failed records the result of the detection in start.
func (s *schemaRetry) failed(err error) {
	s.pending = !isRefused(err)
}

// run calls detect if the detection is still pending. It returns an error if ClickHouse gave no
// answer, so that the batch is retried instead of being written without the optional columns.
func (s *schemaRetry) run(detect func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.pending {
		return nil
	}
	if err := detect(); err != nil && !isRefused(err) {
		return fmt.Errorf("schema detection failed: %w", err)
	}
	// No detection may run from here on, because inserts read its result without the lock.
	s.pending = false
	return nil
}

// isRefused reports whether ClickHouse answered with an error, for example because the user may
// not describe the table. It can still accept inserts, so the exporter continues without the
// optional columns.
func isRefused(err error) bool {
	var exception *clickhouse.Exception
	return errors.As(err, &exception)
}
