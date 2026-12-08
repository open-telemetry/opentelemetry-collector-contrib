// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package processscraper

import (
	"testing"

	"github.com/shirou/gopsutil/v4/process"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processscraper/internal/metadata"
)

func TestDisableUnsupportedDiskMetrics(t *testing.T) {
	tests := []struct {
		name               string
		goos               string
		wantDiskIo         bool
		wantDiskIoV1       bool
		wantDiskOperations bool
		wantWarnings       []string
	}{
		{
			name:               "freebsd disables process.disk.io",
			goos:               "freebsd",
			wantDiskIo:         false,
			wantDiskIoV1:       false,
			wantDiskOperations: true,
			wantWarnings:       []string{"process.disk.io", "process.disk.io@v1"},
		},
		{
			name:               "darwin disables process.disk.operations",
			goos:               "darwin",
			wantDiskIo:         true,
			wantDiskIoV1:       true,
			wantDiskOperations: false,
			wantWarnings:       []string{"process.disk.operations"},
		},
		{
			name:               "linux keeps all disk metrics",
			goos:               "linux",
			wantDiskIo:         true,
			wantDiskIoV1:       true,
			wantDiskOperations: true,
		},
		{
			name:               "windows keeps all disk metrics",
			goos:               "windows",
			wantDiskIo:         true,
			wantDiskIoV1:       true,
			wantDiskOperations: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
			cfg.MetricsBuilderConfig.Metrics.ProcessDiskIo.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.ProcessDiskIoV1.Enabled = true
			cfg.MetricsBuilderConfig.Metrics.ProcessDiskOperations.Enabled = true

			disableUnsupportedDiskMetrics(tt.goos, cfg, zap.New(core))

			assert.Equal(t, tt.wantDiskIo, cfg.MetricsBuilderConfig.Metrics.ProcessDiskIo.Enabled)
			assert.Equal(t, tt.wantDiskIoV1, cfg.MetricsBuilderConfig.Metrics.ProcessDiskIoV1.Enabled)
			assert.Equal(t, tt.wantDiskOperations, cfg.MetricsBuilderConfig.Metrics.ProcessDiskOperations.Enabled)
			require.Equal(t, len(tt.wantWarnings), logs.Len())
			for i, metric := range tt.wantWarnings {
				assert.Contains(t, logs.All()[i].Message, metric+" ")
			}
		})
	}
}

func TestDisableUnsupportedDiskMetrics_NoopWhenDisabled(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
	cfg.MetricsBuilderConfig.Metrics.ProcessDiskIo.Enabled = false
	cfg.MetricsBuilderConfig.Metrics.ProcessDiskIoV1.Enabled = false

	disableUnsupportedDiskMetrics("freebsd", cfg, zap.New(core))

	assert.Equal(t, 0, logs.Len())
}

func TestDiskIOBytes(t *testing.T) {
	io := &process.IOCountersStat{ReadBytes: 1, WriteBytes: 2, DiskReadBytes: 3, DiskWriteBytes: 4}

	read, write := diskIOBytes("darwin", io)
	assert.Equal(t, uint64(3), read)
	assert.Equal(t, uint64(4), write)

	for _, goos := range []string{"linux", "windows", "freebsd", "aix"} {
		read, write = diskIOBytes(goos, io)
		assert.Equal(t, uint64(1), read, goos)
		assert.Equal(t, uint64(2), write, goos)
	}
}
