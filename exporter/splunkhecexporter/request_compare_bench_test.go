// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunkhecexporter

import (
	"testing"

	"go.opentelemetry.io/collector/exporter"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/splunkhecexporter/internal/metadata"
)

func BenchmarkFeatureGateLogs(b *testing.B) {
	data := createLogData(10, 1, 100)
	benchmarkFeatureGatePath(b, metadata.ExporterSplunkhecUseRequestTypeFeatureGate.ID(), newLogsClient,
		data, func(c *client, d plog.Logs) error {
			return c.pushLogData(b.Context(), d)
		}, func(c *client) xexporterhelper.RequestConverterFunc[plog.Logs] { return newLogsRequestConverter(c) })
}

func BenchmarkFeatureGateTraces(b *testing.B) {
	data := createTraceData(10, 100)
	benchmarkFeatureGatePath(b, metadata.ExporterSplunkhecUseRequestTypeFeatureGate.ID(), newTracesClient,
		data, func(c *client, d ptrace.Traces) error {
			return c.pushTraceData(b.Context(), d)
		}, func(c *client) xexporterhelper.RequestConverterFunc[ptrace.Traces] {
			return newTracesRequestConverter(c)
		})
}

func BenchmarkFeatureGateMetrics(b *testing.B) {
	data := createMetricsData(10, 100)
	benchmarkFeatureGatePath(b, metadata.ExporterSplunkhecUseRequestTypeFeatureGate.ID(), newMetricsClient,
		data, func(c *client, d pmetric.Metrics) error {
			return c.pushMetricsData(b.Context(), d)
		}, func(c *client) xexporterhelper.RequestConverterFunc[pmetric.Metrics] {
			return newMetricsRequestConverter(c)
		})
}

func BenchmarkFeatureGateProfiles(b *testing.B) {
	data := benchmarkProfiles()
	benchmarkFeatureGatePath(b, metadata.ExporterSplunkhecUseRequestTypeFeatureGate.ID(), newProfilesClient,
		data, func(c *client, d pprofile.Profiles) error {
			return c.pushProfilesData(b.Context(), d)
		}, func(c *client) xexporterhelper.RequestConverterFunc[pprofile.Profiles] {
			return newProfilesRequestConverter(c)
		})
}

func benchmarkFeatureGatePath[T any](
	b *testing.B,
	gateID string,
	newClientFn func(exporter.Settings, *Config) *client,
	data T,
	legacy func(*client, T) error,
	converter func(*client) xexporterhelper.RequestConverterFunc[T],
) {
	b.Helper()
	for _, enabled := range []bool{true, false} {
		b.Run(map[bool]string{false: "gate_disabled", true: "gate_enabled"}[enabled], func(b *testing.B) {
			gate := metadata.ExporterSplunkhecUseRequestTypeFeatureGate
			previous := gate.IsEnabled()
			if err := featuregate.GlobalRegistry().Set(gateID, enabled); err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := featuregate.GlobalRegistry().Set(gateID, previous); err != nil {
					b.Error(err)
				}
			})

			cfg := createDefaultConfig().(*Config)
			set := exportertest.NewNopSettings(metadata.Type)
			c := newClientFn(set, cfg)
			c.hecWorker = &mockHecWorker{}
			convert := converter(c)
			pusher := newHECRequestPusher(c)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				var err error
				if gate.IsEnabled() {
					var req xexporterhelper.Request
					req, err = convert(b.Context(), data)
					if err == nil {
						err = pusher(b.Context(), req)
					}
				} else {
					err = legacy(c, data)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func benchmarkProfiles() pprofile.Profiles {
	profiles := pprofile.NewProfiles()
	dict := profiles.Dictionary()
	dict.StackTable().AppendEmpty()
	dict.StringTable().Append("")
	dict.StringTable().Append("cpu")
	dict.StringTable().Append("nanoseconds")
	profile := profiles.ResourceProfiles().AppendEmpty().ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
	profile.SampleType().SetTypeStrindex(1)
	profile.SampleType().SetUnitStrindex(2)
	profile.Samples().AppendEmpty().Values().Append(1)
	return profiles
}
