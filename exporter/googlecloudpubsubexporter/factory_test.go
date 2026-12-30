// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudpubsubexporter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/exporter/exportertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/googlecloudpubsubexporter/internal/metadata"
)

func TestCreateDefaultConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	assert.NotNil(t, cfg, "failed to create default config")
	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
}

func TestType(t *testing.T) {
	factory := NewFactory()
	assert.Equal(t, metadata.Type, factory.Type())
}

func TestCreateTraces(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	eCfg := cfg.(*Config)
	eCfg.Endpoint = "http://testing.invalid"

	te, err := factory.CreateTraces(
		t.Context(),
		exportertest.NewNopSettings(metadata.Type),
		eCfg,
	)
	assert.NoError(t, err)
	assert.NotNil(t, te, "failed to create trace exporter")
}

func TestCreateMetrics(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	eCfg := cfg.(*Config)
	eCfg.Endpoint = "http://testing.invalid"

	me, err := factory.CreateMetrics(
		t.Context(),
		exportertest.NewNopSettings(metadata.Type),
		eCfg,
	)
	assert.NoError(t, err)
	assert.NotNil(t, me, "failed to create metrics exporter")
}

func TestLogsCreateExporter(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	eCfg := cfg.(*Config)
	eCfg.Endpoint = "http://testing.invalid"

	me, err := factory.CreateLogs(
		t.Context(),
		exportertest.NewNopSettings(metadata.Type),
		eCfg,
	)
	assert.NoError(t, err)
	assert.NotNil(t, me, "failed to create logs exporter")
}

func TestEnsureExporter(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	eCfg := cfg.(*Config)
	eCfg.Endpoint = "http://testing.invalid"

	exporter1, createErr := ensureExporter(exportertest.NewNopSettings(metadata.Type), eCfg)
	require.NoError(t, createErr)
	exporter2, createErr := ensureExporter(exportertest.NewNopSettings(metadata.Type), eCfg)
	require.NoError(t, createErr)
	assert.Equal(t, exporter1, exporter2)
}

func TestEnsureExporterRejectsInvalidSettings(t *testing.T) {
	for name, cfg := range map[string]*Config{
		"compression": {Compression: "invalid"},
		"watermark":   {Watermark: WatermarkConfig{Behavior: "invalid"}},
	} {
		t.Run(name, func(t *testing.T) {
			exp, err := ensureExporter(exportertest.NewNopSettings(metadata.Type), cfg)
			require.Error(t, err)
			assert.Nil(t, exp)
			assert.NotContains(t, exporters, cfg)
		})
	}
}
