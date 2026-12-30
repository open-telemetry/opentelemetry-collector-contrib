// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter"

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusexporter/internal/metadata"
)

var (
	conversionDropAttrOpt = metric.WithAttributeSet(attribute.NewSet(attribute.String("stage", "conversion")))
	gatherDropAttrOpt     = metric.WithAttributeSet(attribute.NewSet(attribute.String("stage", "gather")))
)

type prometheusExporter struct {
	config       Config
	name         string
	endpoint     string
	shutdownFunc func(ctx context.Context) error
	handler      http.Handler
	collector    *collector
	registry     *prometheus.Registry
	telemetry    *metadata.TelemetryBuilder
	settings     component.TelemetrySettings
	stopCh       chan struct{} // signals the background metric cleanup goroutine to stop
}

func countGatherErrors(err error) int64 {
	if err == nil {
		return 0
	}
	if multiErr, ok := errors.AsType[prometheus.MultiError](err); ok {
		return int64(len(multiErr))
	}
	return 1
}

func newScrapeHandler(gatherer prometheus.Gatherer, opts promhttp.HandlerOpts, telemetry *metadata.TelemetryBuilder) http.Handler {
	if telemetry == nil {
		return promhttp.HandlerFor(gatherer, opts)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		reqGatherer := prometheus.GathererFunc(func() ([]*dto.MetricFamily, error) {
			mfs, err := gatherer.Gather()
			if err != nil {
				if dropped := countGatherErrors(err); dropped > 0 {
					telemetry.ExporterPrometheusScrapeDroppedSeries.Add(ctx, dropped, gatherDropAttrOpt)
				}
			}
			return mfs, err
		})

		promhttp.HandlerFor(reqGatherer, opts).ServeHTTP(w, r)
	})
}

var errBlankPrometheusAddress = errors.New("expecting a non-blank address to run the Prometheus metrics handler")

func newPrometheusExporter(config *Config, set exporter.Settings) (*prometheusExporter, error) {
	addr := strings.TrimSpace(config.ServerConfig.NetAddr.Endpoint)
	if strings.TrimSpace(config.ServerConfig.NetAddr.Endpoint) == "" {
		return nil, errBlankPrometheusAddress
	}

	// Return error early because newCollector
	// will call logger.Error if it fails to build the namespace.
	if set.Logger == nil {
		return nil, errors.New("nil logger")
	}

	telemetryBuilder, err := metadata.NewTelemetryBuilder(set.TelemetrySettings)
	if err != nil {
		return nil, err
	}

	collector := newCollector(config, set.Logger, telemetryBuilder)
	if err := telemetryBuilder.RegisterExporterPrometheusActiveSeriesCallback(
		func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(collector.accumulator.activeSeries())
			return nil
		},
	); err != nil {
		telemetryBuilder.Shutdown()
		return nil, err
	}

	registry := prometheus.NewRegistry()
	if err := registry.Register(collector); err != nil {
		telemetryBuilder.Shutdown()
		return nil, fmt.Errorf("register Prometheus collector: %w", err)
	}
	return &prometheusExporter{
		config:       *config,
		name:         set.ID.String(),
		endpoint:     addr,
		collector:    collector,
		registry:     registry,
		telemetry:    telemetryBuilder,
		shutdownFunc: func(_ context.Context) error { return nil },
		handler: newScrapeHandler(
			registry,
			promhttp.HandlerOpts{
				ErrorHandling:     promhttp.ContinueOnError,
				ErrorLog:          newPromLogger(set.Logger),
				EnableOpenMetrics: config.EnableOpenMetrics,
			},
			telemetryBuilder,
		),
		settings: set.TelemetrySettings,
	}, nil
}

func (pe *prometheusExporter) Start(ctx context.Context, host component.Host) error {
	ln, err := pe.config.ServerConfig.ToListener(ctx)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", pe.handler)
	srv, err := pe.config.ServerConfig.ToServer(ctx, host.GetExtensions(), pe.settings, mux)
	if err != nil {
		lnerr := ln.Close()
		return errors.Join(err, lnerr)
	}
	pe.shutdownFunc = func(ctx context.Context) error {
		return srv.Shutdown(ctx)
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			pe.settings.Logger.Error("Prometheus HTTP server failed", zap.Error(err))
		}
	}()

	// Start a background goroutine that periodically evicts expired metric families.
	// Without this, cleanup only happens during Collect() (i.e. when Prometheus scrapes).
	// If no scraper is active, stale entries in metricFamilies accumulate indefinitely,
	// causing unbounded memory growth. See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/41123
	if pe.collector.metricExpiration > 0 {
		pe.stopCh = make(chan struct{})
		go func(stopCh chan struct{}) {
			ticker := time.NewTicker(pe.collector.metricExpiration)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					pe.collector.accumulator.cleanupExpired()
					pe.collector.cleanupMetricFamilies()
				case <-stopCh:
					return
				}
			}
		}(pe.stopCh)
	}

	return nil
}

func (pe *prometheusExporter) ConsumeMetrics(_ context.Context, md pmetric.Metrics) error {
	n := 0
	rmetrics := md.ResourceMetrics()
	for i := 0; i < rmetrics.Len(); i++ {
		n += pe.collector.processMetrics(rmetrics.At(i))
	}

	return nil
}

func (pe *prometheusExporter) Shutdown(ctx context.Context) error {
	if pe.telemetry != nil {
		pe.telemetry.Shutdown()
	}
	if pe.stopCh != nil {
		close(pe.stopCh)
		pe.stopCh = nil
	}
	return pe.shutdownFunc(ctx)
}
