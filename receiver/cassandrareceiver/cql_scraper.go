// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cassandrareceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver"

import (
	"context"
	"crypto/tls"
	"fmt"
	"sync"
	"time"

	"github.com/gocql/gocql"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver/internal/metadata"
)

type cqlMetricsScraper struct {
	connectionConfig *gocql.ClusterConfig
	session          *gocql.Session
	endpoint         resolvedEndpoint
	mb               *metadata.MetricsBuilder
	resourceConfig   metadata.ResourceAttributesConfig
	logger           *zap.Logger
	mu               sync.Mutex
	versionLogged    bool
}

func newCQLMetricsScraper(cfg *Config, settings receiver.Settings) (scraper.Metrics, error) {
	endpoint, err := resolveEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("invalid Cassandra endpoint %q: %w", cfg.Endpoint, err)
	}
	cluster := gocql.NewCluster(endpoint.host)
	cluster.Port = int(endpoint.port)
	cluster.ProtoVersion = 4
	cluster.Timeout = 5 * time.Second
	cluster.ConnectTimeout = 5 * time.Second
	cluster.Authenticator = gocql.PasswordAuthenticator{Username: cfg.Username, Password: string(cfg.Password)}
	if cfg.CQL.TLS.InsecureSkipVerify {
		cluster.SslOpts = &gocql.SslOptions{Config: &tls.Config{InsecureSkipVerify: true}}
	}
	s := &cqlMetricsScraper{connectionConfig: cluster, endpoint: endpoint, mb: metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings), resourceConfig: cfg.MetricsBuilderConfig.ResourceAttributes, logger: settings.Logger}
	return scraper.NewMetrics(s.scrape, scraper.WithStart(s.start), scraper.WithShutdown(s.shutdown))
}

func (s *cqlMetricsScraper) start(ctx context.Context, _ component.Host) error {
	if err := s.connect(); err != nil {
		s.logger.Warn("Cassandra is unavailable during receiver startup; connection will be retried during collection", zap.Error(err))
		return nil
	}
	s.detectVersion(ctx)
	return nil
}

func (s *cqlMetricsScraper) connect() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		return nil
	}
	session, err := s.connectionConfig.CreateSession()
	if err != nil {
		return fmt.Errorf("connect to Cassandra node %q: %w", s.endpoint.address, err)
	}
	s.session = session
	return nil
}

func (s *cqlMetricsScraper) shutdown(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		s.session.Close()
	}
	return nil
}

func (s *cqlMetricsScraper) scrape(ctx context.Context) (pmetric.Metrics, error) {
	if err := s.connect(); err != nil {
		return pmetric.NewMetrics(), err
	}
	s.detectVersion(ctx)
	if err := s.scrapeReadMetrics(ctx); err != nil {
		return pmetric.NewMetrics(), err
	}
	if err := s.scrapeWriteMetrics(ctx); err != nil {
		return pmetric.NewMetrics(), err
	}
	rb := metadata.NewResourceBuilder(s.resourceConfig)
	s.setResourceAttributes(rb)
	return s.mb.Emit(metadata.WithResource(rb.Emit())), nil
}

func (s *cqlMetricsScraper) detectVersion(ctx context.Context) {
	s.mu.Lock()
	if s.versionLogged {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	var version string
	if err := s.session.Query("SELECT release_version FROM system.local").WithContext(ctx).Scan(&version); err != nil {
		s.logger.Warn("Failed to detect Cassandra version", zap.String("server.address", s.endpoint.address), zap.Error(err))
		return
	}
	s.mu.Lock()
	if !s.versionLogged {
		s.logger.Info("Detected Cassandra version", zap.String("server.address", s.endpoint.address), zap.String("version", version))
		s.versionLogged = true
	}
	s.mu.Unlock()
}

func (s *cqlMetricsScraper) setResourceAttributes(rb *metadata.ResourceBuilder) {
	rb.SetServerAddress(s.endpoint.address)
	rb.SetServerPort(s.endpoint.port)
	rb.SetServiceInstanceID(newServiceInstanceID(s.endpoint.seed))
}

func (s *cqlMetricsScraper) scrapeReadMetrics(ctx context.Context) error {
	return s.scrapeLatencyTable(ctx, "read", "system_views.local_read_latency")
}

func (s *cqlMetricsScraper) scrapeWriteMetrics(ctx context.Context) error {
	return s.scrapeLatencyTable(ctx, "write", "system_views.local_write_latency")
}

func (s *cqlMetricsScraper) scrapeLatencyTable(ctx context.Context, operation, table string) error {
	query := fmt.Sprintf("SELECT keyspace_name, table_name, count, per_second, p50th_ms FROM %s", table)
	iter := s.session.Query(query).WithContext(ctx).Iter()
	var keyspace, tableName string
	var count int64
	var rate, p50 float64
	for iter.Scan(&keyspace, &tableName, &count, &rate, &p50) {
		ts := pcommon.NewTimestampFromTime(time.Now())
		if operation == "read" {
			s.mb.RecordCassandraReadOperationsDataPoint(ts, count, keyspace, tableName)
			s.mb.RecordCassandraReadOperationsPerSecondDataPoint(ts, rate, keyspace, tableName)
			s.mb.RecordCassandraReadLatencyP50DataPoint(ts, p50, keyspace, tableName)
		} else {
			s.mb.RecordCassandraWriteOperationsDataPoint(ts, count, keyspace, tableName)
			s.mb.RecordCassandraWriteOperationsPerSecondDataPoint(ts, rate, keyspace, tableName)
		}
	}
	if err := iter.Close(); err != nil {
		return fmt.Errorf("query %s on node %q: %w", table, s.endpoint.address, err)
	}
	return nil
}
