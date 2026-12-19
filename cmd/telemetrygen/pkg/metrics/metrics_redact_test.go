// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/config"
)

func TestMetricsConfigRedactsHeaders(t *testing.T) {
	core, logs := observer.New(zapcore.InfoLevel)
	cfg := &Config{}
	cfg.Headers = config.KeyValue{"Authorization": "Bearer sk-live-SECRET"}

	logStartConfig(zap.New(core), cfg)

	require.Equal(t, 1, logs.Len())
	encoded, err := json.Marshal(logs.All()[0].ContextMap())
	require.NoError(t, err)
	assert.Contains(t, string(encoded), "Authorization")
	assert.Contains(t, string(encoded), "[REDACTED]")
	assert.NotContains(t, string(encoded), "sk-live-SECRET")
	// The real config is not modified.
	assert.Equal(t, "Bearer sk-live-SECRET", cfg.Headers["Authorization"])
}
