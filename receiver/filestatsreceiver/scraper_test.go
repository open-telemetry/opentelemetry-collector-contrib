// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filestatsreceiver

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/filestatsreceiver/internal/metadata"
)

type fileInfoWithoutSystemData struct{ os.FileInfo }

func (fileInfoWithoutSystemData) Sys() any { return nil }

func TestCollectStatsWithoutSystemData(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	require.NoError(t, err)
	cfg := newDefaultConfig().(*Config)
	cfg.MetricsBuilderConfig.Metrics.FileAtime.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.FileCtime.Enabled = true
	s := newScraper(cfg, receivertest.NewNopSettings(metadata.Type))

	collectStats(0, fileInfoWithoutSystemData{info}, s.mb, s.logger)

	require.Zero(t, s.mb.Emit().MetricCount())
}

func Test_Scrape(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := newDefaultConfig().(*Config)
	cfg.Include = filepath.Join(tmpDir, "*.log")
	s := newScraper(cfg, receivertest.NewNopSettings(metadata.Type))
	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 0, metrics.ResourceMetrics().Len())
	logFile := filepath.Join(tmpDir, "my.log")
	err = os.WriteFile(logFile, []byte("something"), 0o600)
	t.Cleanup(func() {
		_ = os.Remove(tmpDir)
	})
	require.NoError(t, err)
	fileinfo, err := os.Stat(logFile)
	require.NoError(t, err)
	require.Equal(t, int64(9), fileinfo.Size())
	matches, err := doublestar.FilepathGlob(cfg.Include)
	require.NoError(t, err)
	require.Equal(t, []string{logFile}, matches)
	metrics, err = s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())
	require.Equal(t, 2, metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().Len())
	mTimeMetric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, "file.mtime", mTimeMetric.Name())
	require.Equal(t, fileinfo.ModTime().Unix(), mTimeMetric.Sum().DataPoints().At(0).IntValue())
	sizeMetric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(1)
	require.Equal(t, "file.size", sizeMetric.Name())
	require.Equal(t, int64(9), sizeMetric.Gauge().DataPoints().At(0).IntValue())
}

func Test_Scrape_All(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := newDefaultConfig().(*Config)
	cfg.Include = filepath.Join(tmpDir, "*.log")
	cfg.MetricsBuilderConfig.Metrics.FileAtime.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.FileCtime.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.FileCount.Enabled = true

	s := newScraper(cfg, receivertest.NewNopSettings(metadata.Type))
	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())
	fileCount := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, int64(0), fileCount.Gauge().DataPoints().At(0).IntValue())
	require.Equal(t, "file.count", fileCount.Name())
	logFile := filepath.Join(tmpDir, "my.log")
	err = os.WriteFile(logFile, []byte("something"), 0o600)
	t.Cleanup(func() {
		_ = os.Remove(tmpDir)
	})
	require.NoError(t, err)
	fileinfo, err := os.Stat(logFile)
	require.NoError(t, err)
	require.Equal(t, int64(9), fileinfo.Size())
	matches, err := doublestar.FilepathGlob(cfg.Include)
	require.NoError(t, err)
	require.Equal(t, []string{logFile}, matches)
	metrics, err = s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, metrics.ResourceMetrics().Len())
	require.Equal(t, 4, metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().Len())
	require.Equal(t, 1, metrics.ResourceMetrics().At(1).ScopeMetrics().At(0).Metrics().Len())
	aTimeMetric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, "file.atime", aTimeMetric.Name())
	require.Equal(t, fileinfo.ModTime().Unix(), aTimeMetric.Sum().DataPoints().At(0).IntValue())
	cTimeMetric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(1)
	require.Equal(t, "file.ctime", cTimeMetric.Name())
	require.Equal(t, fileinfo.ModTime().Unix(), cTimeMetric.Sum().DataPoints().At(0).IntValue())
	mTimeMetric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(2)
	require.Equal(t, "file.mtime", mTimeMetric.Name())
	require.Equal(t, fileinfo.ModTime().Unix(), mTimeMetric.Sum().DataPoints().At(0).IntValue())
	sizeMetric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(3)
	require.Equal(t, "file.size", sizeMetric.Name())
	require.Equal(t, int64(9), sizeMetric.Gauge().DataPoints().At(0).IntValue())
	fileCount = metrics.ResourceMetrics().At(1).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, "file.count", fileCount.Name())
	require.Equal(t, int64(1), fileCount.Gauge().DataPoints().At(0).IntValue())
	// file.include is opt-in, so it must not be present by default.
	_, ok := fileCount.Gauge().DataPoints().At(0).Attributes().Get("file.include")
	require.False(t, ok)
}

func Test_Scrape_FileCount_IncludeAttribute(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := newDefaultConfig().(*Config)
	cfg.Include = filepath.Join(tmpDir, "*.log")
	// Isolate file.count by disabling the default per-file metrics.
	cfg.MetricsBuilderConfig.Metrics.FileMtime.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.FileSize.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.FileCount.Enabled = true
	cfg.MetricsBuilderConfig.Metrics.FileCount.EnabledAttributes = []metadata.FileCountMetricAttributeKey{
		metadata.FileCountMetricAttributeKeyFileInclude,
	}

	logFile := filepath.Join(tmpDir, "my.log")
	err := os.WriteFile(logFile, []byte("something"), 0o600)
	require.NoError(t, err)

	s := newScraper(cfg, receivertest.NewNopSettings(metadata.Type))
	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.ResourceMetrics().Len())
	fileCount := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, "file.count", fileCount.Name())
	require.Equal(t, int64(1), fileCount.Gauge().DataPoints().At(0).IntValue())
	includeValue, ok := fileCount.Gauge().DataPoints().At(0).Attributes().Get("file.include")
	require.True(t, ok)
	require.Equal(t, cfg.Include, includeValue.Str())
}
