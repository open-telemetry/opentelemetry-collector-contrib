// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awsemfexporter

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/featuregate"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awsemfexporter/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/awsutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	tests := []struct {
		id       component.ID
		expected component.Config
	}{
		{
			id:       component.NewIDWithName(metadata.Type, ""),
			expected: createDefaultConfig(),
		},
		{
			id: component.NewIDWithName(metadata.Type, "1"),
			expected: &Config{
				TimeoutSettings: exporterhelper.TimeoutConfig{Timeout: 15 * time.Second},
				AWSSessionSettings: awsutil.AWSSessionSettings{
					NumberOfWorkers:       8,
					Endpoint:              "",
					RequestTimeoutSeconds: 30,
					MaxRetries:            2,
					NoVerifySSL:           false,
					ProxyAddress:          "",
					Region:                "us-west-2",
					RoleARN:               "arn:aws:iam::123456789:role/monitoring-EKS-NodeInstanceRole",
				},
				LogGroupName:          "",
				LogStreamName:         "",
				DimensionRollupOption: "ZeroAndSingleDimensionRollup",
				OutputDestination:     "cloudwatch",
				Version:               "1",
				logger:                zap.NewNop(),
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "resource_attr_to_label"),
			expected: &Config{
				TimeoutSettings: exporterhelper.NewDefaultTimeoutConfig(),
				AWSSessionSettings: awsutil.AWSSessionSettings{
					NumberOfWorkers:       8,
					Endpoint:              "",
					RequestTimeoutSeconds: 30,
					MaxRetries:            2,
					NoVerifySSL:           false,
					ProxyAddress:          "",
					Region:                "",
					RoleARN:               "",
				},
				LogGroupName:          "",
				LogStreamName:         "",
				DimensionRollupOption: "ZeroAndSingleDimensionRollup",
				OutputDestination:     "cloudwatch",
				Version:               "1",
				//nolint:staticcheck // test deprecated field
				ResourceToTelemetrySettings: resourcetotelemetry.Settings{Enabled: true},
				logger:                      zap.NewNop(),
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "metric_descriptors"),
			expected: &Config{
				TimeoutSettings: exporterhelper.NewDefaultTimeoutConfig(),
				AWSSessionSettings: awsutil.AWSSessionSettings{
					NumberOfWorkers:       8,
					Endpoint:              "",
					RequestTimeoutSeconds: 30,
					MaxRetries:            2,
					NoVerifySSL:           false,
					ProxyAddress:          "",
					Region:                "",
					RoleARN:               "",
				},
				LogGroupName:          "",
				LogStreamName:         "",
				DimensionRollupOption: "ZeroAndSingleDimensionRollup",
				OutputDestination:     "cloudwatch",
				Version:               "1",
				MetricDescriptors: []MetricDescriptor{{
					MetricName: "memcached_current_items",
					Unit:       "Count",
					Overwrite:  true,
				}},
				logger: zap.NewNop(),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig()

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			assert.NoError(t, confmap.Validate(cfg))
			assert.Equal(t, tt.expected, cfg)
		})
	}
}

func TestTimeoutConfigValidate(t *testing.T) {
	for _, timeout := range []string{"0s", "-1s"} {
		t.Run(timeout, func(t *testing.T) {
			cfg := NewFactory().CreateDefaultConfig()
			require.NoError(t, confmap.NewFromStringMap(map[string]any{"timeout": timeout}).Unmarshal(cfg))
			err := confmap.Validate(cfg)
			if timeout == "-1s" {
				require.ErrorContains(t, err, "timeout value must be greater than or equal to 0")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestConfigValidate(t *testing.T) {
	incorrectDescriptor := []MetricDescriptor{
		{MetricName: ""},
		{Unit: "Count", MetricName: "apiserver_total", Overwrite: true},
		{Unit: "INVALID", MetricName: "404"},
		{Unit: "Megabytes", MetricName: "memory_usage"},
	}
	cfg := &Config{
		AWSSessionSettings: awsutil.AWSSessionSettings{
			RequestTimeoutSeconds: 30,
			MaxRetries:            1,
		},
		DimensionRollupOption: "ZeroAndSingleDimensionRollup",
		MetricDescriptors:     incorrectDescriptor,
		logger:                zap.NewNop(),
	}
	assert.NoError(t, confmap.Validate(cfg))

	assert.Len(t, cfg.MetricDescriptors, 2)
	assert.Equal(t, []MetricDescriptor{
		{Unit: "Count", MetricName: "apiserver_total", Overwrite: true},
		{Unit: "Megabytes", MetricName: "memory_usage"},
	}, cfg.MetricDescriptors)
}

func TestConfigValidateDropsDeclarationWithInvalidSelector(t *testing.T) {
	cfg := &Config{
		AWSSessionSettings: awsutil.AWSSessionSettings{
			RequestTimeoutSeconds: 30,
			MaxRetries:            1,
		},
		DimensionRollupOption: "ZeroAndSingleDimensionRollup",
		MetricDeclarations: []*MetricDeclaration{
			{MetricNameSelectors: []string{"[unclosed"}},
			{MetricNameSelectors: []string{"^valid$"}},
		},
		logger: zap.NewNop(),
	}

	assert.NoError(t, confmap.Validate(cfg))

	// The declaration with the invalid selector is dropped, the valid one is kept.
	require.Len(t, cfg.MetricDeclarations, 1)
	assert.Equal(t, []string{"^valid$"}, cfg.MetricDeclarations[0].MetricNameSelectors)
}

func TestRetentionValidateCorrect(t *testing.T) {
	cfg := &Config{
		AWSSessionSettings: awsutil.AWSSessionSettings{
			RequestTimeoutSeconds: 30,
			MaxRetries:            1,
		},
		DimensionRollupOption: "ZeroAndSingleDimensionRollup",
		LogRetention:          365,
		logger:                zap.NewNop(),
	}
	assert.NoError(t, confmap.Validate(cfg))
}

func TestRetentionValidateWrong(t *testing.T) {
	wrongcfg := &Config{
		AWSSessionSettings: awsutil.AWSSessionSettings{
			RequestTimeoutSeconds: 30,
			MaxRetries:            1,
		},
		DimensionRollupOption: "ZeroAndSingleDimensionRollup",
		LogRetention:          366,
		logger:                zap.NewNop(),
	}
	assert.Error(t, confmap.Validate(wrongcfg))
}

func TestValidateTags(t *testing.T) {
	// Create *string values for tags inputs
	basicValue := "avalue"
	wrongRegexValue := "***"
	emptyValue := ""
	tooLongValue := strings.Repeat("a", 257)

	// Create a map with no items and then one with too many items for testing
	bigMap := make(map[string]string)
	for i := range 51 {
		bigMap[strconv.Itoa(i)] = basicValue
	}

	tests := []struct {
		id           component.ID
		tags         map[string]string
		errorMessage string
	}{
		{
			id:   component.NewIDWithName(metadata.Type, "validate-correct"),
			tags: map[string]string{"basicKey": basicValue},
		},
		{
			id:           component.NewIDWithName(metadata.Type, "too-little-tags"),
			tags:         make(map[string]string),
			errorMessage: "invalid amount of items. Please input at least 1 tag or remove the tag field",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "too-many-tags"),
			tags:         bigMap,
			errorMessage: "invalid amount of items. Please input at most 50 tags",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "wrong-key-regex"),
			tags:         map[string]string{"***": basicValue},
			errorMessage: "key - *** does not follow the regex pattern" + `^([\p{L}\p{Z}\p{N}_.:/=+\-@]+)$`,
		},
		{
			id:           component.NewIDWithName(metadata.Type, "wrong-value-regex"),
			tags:         map[string]string{"basicKey": wrongRegexValue},
			errorMessage: "value - " + wrongRegexValue + " does not follow the regex pattern" + `^([\p{L}\p{Z}\p{N}_.:/=+\-@]*)$`,
		},
		{
			id:           component.NewIDWithName(metadata.Type, "key-too-short"),
			tags:         map[string]string{"": basicValue},
			errorMessage: "key -  has an invalid length. Please use keys with a length of 1 to 128 characters",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "key-too-long"),
			tags:         map[string]string{strings.Repeat("a", 129): basicValue},
			errorMessage: "key - " + strings.Repeat("a", 129) + " has an invalid length. Please use keys with a length of 1 to 128 characters",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "value-too-short"),
			tags:         map[string]string{"basicKey": emptyValue},
			errorMessage: "value - " + emptyValue + " has an invalid length. Please use values with a length of 1 to 256 characters",
		},
		{
			id:           component.NewIDWithName(metadata.Type, "value-too-long"),
			tags:         map[string]string{"basicKey": tooLongValue},
			errorMessage: "value - " + tooLongValue + " has an invalid length. Please use values with a length of 1 to 256 characters",
		},
	}
	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			cfg := &Config{
				AWSSessionSettings: awsutil.AWSSessionSettings{
					RequestTimeoutSeconds: 30,
					MaxRetries:            1,
				},
				DimensionRollupOption: "ZeroAndSingleDimensionRollup",
				Tags:                  tt.tags,
				logger:                zap.NewNop(),
			}
			if tt.errorMessage != "" {
				assert.ErrorContains(t, confmap.Validate(cfg), tt.errorMessage)
				return
			}
			assert.NoError(t, confmap.Validate(cfg))
		})
	}
}

func TestNoDimensionRollupFeatureGate(t *testing.T) {
	err := featuregate.GlobalRegistry().Set("awsemf.nodimrollupdefault", true)
	require.NoError(t, err)
	cfg := createDefaultConfig()

	assert.Equal(t, "NoDimensionRollup", cfg.(*Config).DimensionRollupOption)
	_ = featuregate.GlobalRegistry().Set("awsemf.nodimrollupdefault", false)
}

func TestIsApplicationSignalsEnabled(t *testing.T) {
	tests := []struct {
		name            string
		metricNameSpace string
		logGroupName    string
		expectedResult  bool
	}{
		{
			"validApplicationSignalsEMF",
			"ApplicationSignals",
			"/aws/application-signals/data",
			true,
		},
		{
			"invalidApplicationSignalsLogsGroup",
			"ApplicationSignals",
			"/nonaws/application-signals/eks",
			false,
		},
		{
			"invalidApplicationSignalsMetricNamespace",
			"NonApplicationSignals",
			"/aws/application-signals/data",
			false,
		},
		{
			"invalidApplicationSignalsEMF",
			"NonApplicationSignals",
			"/nonaws/application-signals/eks",
			false,
		},
		{
			"defaultConfig",
			"",
			"",
			false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			factory := NewFactory()
			cfg := factory.CreateDefaultConfig().(*Config)
			if tc.metricNameSpace != "" {
				cfg.Namespace = tc.metricNameSpace
			}
			if tc.logGroupName != "" {
				cfg.LogGroupName = tc.logGroupName
			}

			assert.Equal(t, tc.expectedResult, cfg.isAppSignalsEnabled())
		})
	}
}

func TestDisableLegacyResourceToTelemetryConversionValidation(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.ResourceToTelemetrySettings = resourcetotelemetry.Settings{
		Included: []string{"service*"},
	}
	assert.NoError(t, cfg.Validate())

	cfg.ResourceToTelemetrySettings.Enabled = true //nolint:staticcheck // ignore deprecated field
	require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ExporterAwsemfDisableLegacyResourceToTelemetryConversionFeatureGate.ID(), true))
	defer func() {
		_ = featuregate.GlobalRegistry().Set(metadata.ExporterAwsemfDisableLegacyResourceToTelemetryConversionFeatureGate.ID(), false)
	}()
	assert.Error(t, cfg.Validate())

	cfg.ResourceToTelemetrySettings.Enabled = false //nolint:staticcheck // ignore deprecated field
	assert.NoError(t, cfg.Validate())
}
