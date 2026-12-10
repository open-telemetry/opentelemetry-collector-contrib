// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package isolationforestprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestProcessFeaturesStableFeatureOrder guards against building the feature
// vector in map iteration order, which gives each sample a different layout.
func TestProcessFeaturesStableFeatureOrder(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	p, err := newIsolationForestProcessor(cfg, zap.NewNop())
	require.NoError(t, err)

	features := map[string][]float64{
		"duration":         {100},
		"error":            {1},
		"http.status_code": {500},
		"operation.name":   {7},
		"service.name":     {9},
	}
	const samples = 20
	for range samples {
		p.processFeatures(features, nil)
	}

	forest := p.defaultForest
	forest.windowMutex.RLock()
	defer forest.windowMutex.RUnlock()
	for i := range samples {
		assert.Equal(t, []float64{100, 1, 500, 7, 9}, forest.dataWindow[i], "sample %d", i)
	}
}
