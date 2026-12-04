// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package golden // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func TestNormalizeTimestamps(t *testing.T) {
	dir := filepath.Join("testdata", "timestamp-norm")
	before, err := ReadMetrics(filepath.Join(dir, "before_normalize.yaml"))
	require.NoError(t, err)
	after, err := ReadMetrics(filepath.Join(dir, "after_normalize.yaml"))
	require.NoError(t, err)
	normalizeTimestamps(before)

	require.Equal(t, before, after)
}

func BenchmarkNormalizeManySeries(b *testing.B) {
	metrics := pmetric.NewMetrics()
	points := metrics.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints()
	for i := range 400 {
		dp := points.AppendEmpty()
		dp.Attributes().PutInt("series", int64(i%200))
		dp.SetTimestamp(pcommon.Timestamp(i + 1))
	}
	b.ReportAllocs()
	for b.Loop() {
		normalizeTimestamps(metrics)
	}
}
