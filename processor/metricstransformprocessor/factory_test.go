// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metricstransformprocessor

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/aggregateutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/metricstransformprocessor/internal/metadata"
)

func TestType(t *testing.T) {
	factory := NewFactory()
	pType := factory.Type()
	assert.Equal(t, pType, metadata.Type)
}

func TestCreateDefaultConfig(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	assert.Equal(t, &Config{}, cfg)
	assert.NoError(t, componenttest.CheckConfigStruct(cfg))
}

func TestCreateProcessors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		configName   string
		succeed      bool
		errorMessage string
	}{
		{
			configName: "config_full.yaml",
			succeed:    true,
		},
		{
			configName:   "config_invalid_newname.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("missing required field %q while %q is %v", newNameFieldName, actionFieldName, Insert),
		},
		{
			configName:   "config_invalid_combine_newname.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("missing required field %q while %q is %v", newNameFieldName, actionFieldName, Combine),
		},
		{
			configName:   "config_invalid_combine_aggregationtype.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("missing required field %q while %q is %v", aggregationTypeFieldName, actionFieldName, Combine),
		},
		{
			configName:   "config_invalid_group.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("missing required field %q while %q is %v", groupResourceLabelsFieldName, actionFieldName, Group),
		},
		{
			configName:   "config_invalid_action.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("%q must be in %q", actionFieldName, actions),
		},
		{
			configName:   "config_invalid_include.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("missing required field %q", includeFieldName),
		},
		{
			configName:   "config_invalid_matchtype.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("%q must be in %q", matchTypeFieldName, matchTypes),
		},
		{
			configName:   "config_invalid_label.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: missing required field %q while %q is %v", 1, labelFieldName, actionFieldName, updateLabel),
		},
		{
			configName:   "config_invalid_scale.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: missing required field %q while %q is %v", 1, scaleFieldName, actionFieldName, scaleValue),
		},
		{
			configName:   "config_invalid_regexp.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("%q, error parsing regexp: missing closing ]: `[\\da`", includeFieldName),
		},
		{
			configName:   "config_invalid_aggregationtype.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("%q must be in %q", aggregationTypeFieldName, aggregateutil.AggregationTypes),
		},
		{
			configName:   "config_invalid_operation_action.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: %q must be in %q", 1, actionFieldName, operationActions),
		},
		{
			configName:   "config_invalid_operation_aggregationtype.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: %q must be in %q", 1, aggregationTypeFieldName, aggregateutil.AggregationTypes),
		},
		{
			configName:   "config_invalid_aggregate_labels_missing_aggregationtype.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: missing required field %q while %q is %v", 1, aggregationTypeFieldName, actionFieldName, aggregateLabels),
		},
		{
			configName:   "config_invalid_aggregate_label_values_missing_aggregationtype.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: missing required field %q while %q is %v", 1, aggregationTypeFieldName, actionFieldName, aggregateLabelValues),
		},
		{
			configName:   "config_invalid_submatchcase.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("%q must be in %q", submatchCaseFieldName, submatchCases),
		},
		{
			configName:   "config_invalid_empty_label_set_with_keep.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: %q and %q cannot be used together, use one or the other", 1, labelSetFieldName, keepLabelsFieldName),
		},
		{
			configName:   "config_invalid_keep_labels_action.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: %q is only valid while %q is %v", 1, keepLabelsFieldName, actionFieldName, aggregateLabels),
		},
		{
			configName:   "config_invalid_keep_labels_missing_aggregation_type.yaml",
			succeed:      false,
			errorMessage: fmt.Sprintf("operation %v: missing required field %q while %q is true", 1, aggregationTypeFieldName, keepLabelsFieldName),
		},
	}

	for _, tt := range tests {
		cm, err := confmaptest.LoadConf(filepath.Join("testdata", tt.configName))
		require.NoError(t, err)

		for k := range cm.ToStringMap() {
			// Check if all processor variations that are defined in test config can be actually created
			t.Run(tt.configName, func(t *testing.T) {
				factory := NewFactory()
				cfg := factory.CreateDefaultConfig()

				sub, err := cm.Sub(k)
				require.NoError(t, err)
				require.NoError(t, sub.Unmarshal(cfg))

				tp, tErr := factory.CreateTraces(
					t.Context(),
					processortest.NewNopSettings(metadata.Type),
					cfg,
					consumertest.NewNop(),
				)
				// Not implemented error
				assert.Error(t, tErr)
				assert.Nil(t, tp)

				mp, mErr := factory.CreateMetrics(
					t.Context(),
					processortest.NewNopSettings(metadata.Type),
					cfg,
					consumertest.NewNop(),
				)
				if tt.succeed {
					assert.NotNil(t, mp)
					assert.NoError(t, mErr)
				} else {
					assert.EqualError(t, mErr, tt.errorMessage)
				}
			})
		}
	}
}

func TestFactory_validateConfiguration(t *testing.T) {
	v1 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:   addLabel,
						NewValue: "bar",
					},
				},
			},
		},
	}
	err := validateConfiguration(&v1)
	assert.EqualError(t, err, "operation 1: missing required field \"new_label\" while \"action\" is add_label")

	v2 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:   addLabel,
						NewLabel: "foo",
					},
				},
			},
		},
	}

	err = validateConfiguration(&v2)
	assert.EqualError(t, err, "operation 1: missing required field \"new_value\" while \"action\" is add_label")

	v3 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:   aggregateLabels,
						LabelSet: []string{"label1"},
					},
				},
			},
		},
	}

	err = validateConfiguration(&v3)
	assert.EqualError(t, err, "operation 1: missing required field \"aggregation_type\" while \"action\" is aggregate_labels")

	v4 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:           aggregateLabelValues,
						Label:            "label1",
						AggregatedValues: []string{"value1"},
						NewValue:         "new_value",
					},
				},
			},
		},
	}

	err = validateConfiguration(&v4)
	assert.EqualError(t, err, "operation 1: missing required field \"aggregation_type\" while \"action\" is aggregate_label_values")

	v5 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:          aggregateLabels,
						LabelSet:        []string{"label1"},
						AggregationType: aggregateutil.Sum,
					},
					{
						Action:           aggregateLabelValues,
						Label:            "label1",
						AggregatedValues: []string{"value1"},
						NewValue:         "new_value",
						AggregationType:  aggregateutil.Sum,
					},
				},
			},
		},
	}

	err = validateConfiguration(&v5)
	assert.NoError(t, err)

	v6 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:          aggregateLabelValues,
						AggregationType: aggregateutil.Sum,
						// Label is missing
						AggregatedValues: []string{"value1"},
						NewValue:         "new_value",
					},
				},
			},
		},
	}
	err = validateConfiguration(&v6)
	assert.EqualError(t, err, "operation 1: missing required field \"label\" while \"action\" is aggregate_label_values")

	v7 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:           aggregateLabelValues,
						AggregationType:  aggregateutil.Sum,
						Label:            "label1",
						AggregatedValues: []string{"value1"},
						// NewValue is missing
					},
				},
			},
		},
	}
	err = validateConfiguration(&v7)
	assert.EqualError(t, err, "operation 1: missing required field \"new_value\" while \"action\" is aggregate_label_values")

	v8 := Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "mymetric",
					MatchType: strictMatchType,
				},
				Action: Update,
				Operations: []operation{
					{
						Action:          aggregateLabels,
						AggregationType: aggregateutil.Sum,
						// LabelSet is missing
					},
				},
			},
		},
	}
	err = validateConfiguration(&v8)
	assert.EqualError(t, err, "operation 1: missing required field \"label_set\" while \"action\" is aggregate_labels")
}

func TestBuildHelperConfig_SubmatchCaseCopied(t *testing.T) {
	cfg := &Config{
		Transforms: []transform{
			{
				MetricIncludeFilter: filterConfig{
					Include:   "^(?P<label>.*)_total$",
					MatchType: regexpMatchType,
				},
				Action:          Combine,
				NewName:         "combined",
				AggregationType: aggregateutil.Sum,
				SubmatchCase:    "lower",
			},
		},
	}
	helpers, err := buildHelperConfig(cfg, "1.0.0")
	require.NoError(t, err)
	require.Len(t, helpers, 1)
	assert.Equal(t, submatchCase("lower"), helpers[0].SubmatchCase)
}

func TestCreateProcessorsFilledData(t *testing.T) {
	factory := NewFactory()
	cfg := factory.CreateDefaultConfig()
	oCfg := cfg.(*Config)

	oCfg.Transforms = []transform{
		{
			MetricIncludeFilter: filterConfig{
				Include:   "name",
				MatchType: strictMatchType,
			},
			Action:  Update,
			NewName: "new-name",
			Operations: []operation{
				{
					Action:   addLabel,
					NewLabel: "new-label",
					NewValue: "new-value {{version}}",
				},
				{
					Action:   updateLabel,
					Label:    "label",
					NewLabel: "new-label",
					ValueActions: []valueAction{
						{
							Value:    "value",
							NewValue: "new/value {{version}}",
						},
					},
				},
				{
					Action:          aggregateLabels,
					LabelSet:        []string{"label1", "label2"},
					AggregationType: aggregateutil.Sum,
				},
				{
					Action:           aggregateLabelValues,
					Label:            "label",
					AggregatedValues: []string{"value1", "value2"},
					NewValue:         "new-value",
					AggregationType:  aggregateutil.Sum,
				},
				{
					Action:          aggregateLabels,
					LabelSet:        nil,
					KeepLabels:      true,
					AggregationType: aggregateutil.Sum,
				},
				{
					Action:          aggregateLabels,
					LabelSet:        nil,
					KeepLabels:      false,
					AggregationType: aggregateutil.Sum,
				},
			},
		},
	}

	expData := []internalTransform{
		{
			MetricIncludeFilter: internalFilterStrict{include: "name"},
			Action:              Update,
			NewName:             "new-name",
			Operations: []internalOperation{
				{
					configOperation: &operation{
						Action:   addLabel,
						NewLabel: "new-label",
						NewValue: "new-value v0.0.1",
					},
				},
				{
					configOperation: &operation{
						Action:   updateLabel,
						Label:    "label",
						NewLabel: "new-label",
						ValueActions: []valueAction{
							{
								Value:    "value",
								NewValue: "new/value v0.0.1",
							},
						},
					},
					valueActionsMapping: map[string]string{"value": "new/value v0.0.1"},
				},
				{
					configOperation: &operation{
						Action:          aggregateLabels,
						LabelSet:        []string{"label1", "label2"},
						AggregationType: aggregateutil.Sum,
					},
					labelSetMap: map[string]bool{
						"label1": true,
						"label2": true,
					},
				},
				{
					configOperation: &operation{
						Action:           aggregateLabelValues,
						Label:            "label",
						AggregatedValues: []string{"value1", "value2"},
						NewValue:         "new-value",
						AggregationType:  aggregateutil.Sum,
					},
					aggregatedValuesSet: map[string]bool{
						"value1": true,
						"value2": true,
					},
				},
				{
					configOperation: &operation{
						Action:          aggregateLabels,
						LabelSet:        nil,
						KeepLabels:      true,
						AggregationType: aggregateutil.Sum,
					},
					labelSetMap: map[string]bool{},
				},
				{
					configOperation: &operation{
						Action:          aggregateLabels,
						LabelSet:        nil,
						KeepLabels:      false,
						AggregationType: aggregateutil.Sum,
					},
					labelSetMap: map[string]bool{},
				},
			},
		},
	}

	internalTransforms, err := buildHelperConfig(oCfg, "v0.0.1")
	assert.NoError(t, err)

	for i, expTr := range expData {
		mtpT := internalTransforms[i]
		assert.Equal(t, expTr.NewName, mtpT.NewName)
		assert.Equal(t, expTr.Action, mtpT.Action)
		assert.Equal(t, expTr.MetricIncludeFilter.(internalFilterStrict).include, mtpT.MetricIncludeFilter.(internalFilterStrict).include)
		for j, expOp := range expTr.Operations {
			mtpOp := mtpT.Operations[j]
			assert.Equal(t, expOp.configOperation, mtpOp.configOperation)
			assert.Equal(t, expOp.valueActionsMapping, mtpOp.valueActionsMapping)
			assert.Equal(t, expOp.labelSetMap, mtpOp.labelSetMap)
			assert.Equal(t, expOp.aggregatedValuesSet, mtpOp.aggregatedValuesSet)
		}
	}
}
