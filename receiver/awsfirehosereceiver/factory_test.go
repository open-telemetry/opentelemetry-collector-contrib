// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsfirehosereceiver

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awsfirehosereceiver/internal/metadata"
)

func TestValidConfig(t *testing.T) {
	err := componenttest.CheckConfigStruct(createDefaultConfig())
	require.NoError(t, err)
}

func TestCreateReceiverWithDeprecatedTypeAlias(t *testing.T) {
	factory := NewFactory()
	aliasedFactory, ok := factory.(interface{ DeprecatedAlias() component.Type })
	require.True(t, ok)
	require.Equal(t, component.MustNewType("awsfirehose"), aliasedFactory.DeprecatedAlias())

	for _, name := range []string{"aws_firehose", "awsfirehose", "aws_firehose/my-stream", "awsfirehose/my-stream"} {
		t.Run(name, func(t *testing.T) {
			var id component.ID
			require.NoError(t, id.UnmarshalText([]byte(name)))
			set := receivertest.NewNopSettings(factory.Type())
			set.ID = id
			cfg := factory.CreateDefaultConfig()

			metrics, err := factory.CreateMetrics(t.Context(), set, cfg, consumertest.NewNop())
			require.NoError(t, err)
			require.NotNil(t, metrics)
			require.NoError(t, metrics.Shutdown(t.Context()))

			logs, err := factory.CreateLogs(t.Context(), set, cfg, consumertest.NewNop())
			require.NoError(t, err)
			require.NotNil(t, logs)
			require.NoError(t, logs.Shutdown(t.Context()))
		})
	}
}

func TestCreateMetrics(t *testing.T) {
	r, err := createMetricsReceiver(
		t.Context(),
		receivertest.NewNopSettings(metadata.Type),
		createDefaultConfig(),
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	require.NotNil(t, r)
}

func TestCreateLogsReceiver(t *testing.T) {
	r, err := createLogsReceiver(
		t.Context(),
		receivertest.NewNopSettings(metadata.Type),
		createDefaultConfig(),
		consumertest.NewNop(),
	)
	require.NoError(t, err)
	require.NotNil(t, r)
}
