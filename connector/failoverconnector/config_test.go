// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pipeline"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	testcases := []struct {
		id       component.ID
		expected *Config
	}{
		{
			id: component.NewIDWithName(metadata.Type, "default"),
			expected: &Config{
				QueueSettings: configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
				RetrySettings: defaultRetrySettings(),
				PipelinePriority: [][]pipeline.ID{
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, ""),
					},
				},
				RetryInterval: 10 * time.Minute,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "queue"),
			expected: &Config{
				QueueSettings: configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
				RetrySettings: defaultRetrySettings(),
				PipelinePriority: [][]pipeline.ID{
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "first"),
						pipeline.NewIDWithName(pipeline.SignalTraces, "also_first"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "second"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "third"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "fourth"),
					},
				},
				RetryInterval: 10 * time.Minute,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "full"),
			expected: &Config{
				QueueSettings: configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
				RetrySettings: defaultRetrySettings(),
				PipelinePriority: [][]pipeline.ID{
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "first"),
						pipeline.NewIDWithName(pipeline.SignalTraces, "also_first"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "second"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "third"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "fourth"),
					},
				},
				RetryInterval: 5 * time.Minute,
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "condition"),
			expected: &Config{
				QueueSettings: configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
				RetrySettings: defaultRetrySettings(),
				PipelinePriority: [][]pipeline.ID{
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "first"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "second"),
					},
				},
				RetryInterval: 5 * time.Minute,
				Condition: configoptional.Some(ConditionsConfig{
					ErrorCond: &ErrorCondition{
						Contains: []string{"network failure", "connection refused"},
					},
				}),
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "retry"),
			expected: &Config{
				QueueSettings: configoptional.Some(exporterhelper.NewDefaultQueueConfig()),
				RetrySettings: func() configretry.BackOffConfig {
					retry := configretry.NewDefaultBackOffConfig()
					retry.InitialInterval = time.Second
					retry.MaxInterval = 10 * time.Second
					retry.MaxElapsedTime = time.Minute
					return retry
				}(),
				PipelinePriority: [][]pipeline.ID{
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "first"),
					},
					{
						pipeline.NewIDWithName(pipeline.SignalTraces, "second"),
					},
				},
				RetryInterval: 10 * time.Minute,
				Condition: configoptional.Some(ConditionsConfig{
					ErrorCond: &ErrorCondition{
						Contains: []string{"connection refused"},
					},
				}),
			},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.id.String(), func(t *testing.T) {
			cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
			require.NoError(t, err)

			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tc.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tc.expected, cfg)
		})
	}
}

func TestValidateConfig(t *testing.T) {
	testcases := []struct {
		name string
		id   component.ID
		err  error
	}{
		{
			name: "no priority levels provided",
			id:   component.NewIDWithName(metadata.Type, ""),
			err:  errNoPipelinePriority,
		},
		{
			name: "invalid retry_interval",
			id:   component.NewIDWithName(metadata.Type, "invalid"),
			err:  errInvalidRetryIntervals,
		},
		{
			name: "empty condition block",
			id:   component.NewIDWithName(metadata.Type, "emptycondition"),
			err:  errNoConditionDefined,
		},
		{
			name: "empty error contains string",
			id:   component.NewIDWithName(metadata.Type, "emptyerrorcontains"),
			err:  errEmptyErrorContains,
		},
		{
			name: "retry_on_failure without condition",
			id:   component.NewIDWithName(metadata.Type, "retrynocondition"),
			err:  errRetryRequiresCond,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.id.String(), func(t *testing.T) {
			t.Run(tc.name, func(t *testing.T) {
				cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
				require.NoError(t, err)

				factory := NewFactory()
				cfg := factory.CreateDefaultConfig()

				sub, err := cm.Sub(tc.id.String())
				require.NoError(t, err)
				require.NoError(t, sub.Unmarshal(cfg))

				assert.ErrorContains(t, confmap.Validate(cfg), tc.err.Error())
			})
		})
	}
}
