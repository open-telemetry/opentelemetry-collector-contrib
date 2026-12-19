// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubeletstatsreceiver

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/metadata"
)

func TestCreateMetricsReceiverNodeOptionDeprecationWarning(t *testing.T) {
	tests := []struct {
		name      string
		nodeName  string
		wantWarns bool
	}{
		{
			name:      "node configured",
			nodeName:  "test-node",
			wantWarns: true,
		},
		{
			name:      "node empty",
			nodeName:  "",
			wantWarns: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			observedZapCore, observedLogs := observer.New(zapcore.WarnLevel)
			set := receivertest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(observedZapCore)

			cfg := createDefaultConfig().(*Config)
			cfg.ClientConfig.AuthType = k8sconfig.AuthTypeNone
			cfg.TCPAddrConfig.Endpoint = "localhost:10250"
			cfg.NodeName = tt.nodeName

			rcvr, err := NewFactory().CreateMetrics(t.Context(), set, cfg, consumertest.NewNop())
			require.NoError(t, err)
			require.NotNil(t, rcvr)

			warnLogs := observedLogs.FilterMessageSnippet("`node` option is deprecated")
			if tt.wantWarns {
				require.Equal(t, 1, warnLogs.Len())
				assert.Contains(t, warnLogs.All()[0].Message, deprecatedNodeOptionURL)
				assert.Contains(t, warnLogs.All()[0].Message, "#deprecated-node-option")
			} else {
				assert.Equal(t, 0, warnLogs.Len())
			}
		})
	}
}
