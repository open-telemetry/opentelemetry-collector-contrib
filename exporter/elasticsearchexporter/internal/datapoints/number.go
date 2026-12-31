// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package datapoints // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/datapoints"

import (
	"errors"
	"fmt"
	"math"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"
)

type Number struct {
	pmetric.NumberDataPoint
	elasticsearch.MappingHintGetter
	metric pmetric.Metric
}

type ValueMissingError struct {
	MetricName string
	ValueType  pmetric.NumberDataPointValueType
}

type ValidationError interface {
	error
	ErrorType() string
}

func NewNumber(metric pmetric.Metric, dp pmetric.NumberDataPoint) Number {
	return Number{
		NumberDataPoint:   dp,
		MappingHintGetter: elasticsearch.NewMappingHintGetter(dp.Attributes()),
		metric:            metric,
	}
}

func (e *ValueMissingError) Error() string {
	return fmt.Sprintf("invalid number data point %q, wrong ValueType %s", e.MetricName, e.ValueType)
}

func (*ValueMissingError) ErrorType() string {
	return "number_value_missing"
}

func ErrorType(err error) string {
	if te, ok := errors.AsType[ValidationError](err); ok {
		return te.ErrorType()
	}
	return "unknown"
}

func (dp Number) Validate() error {
	switch dp.ValueType() {
	case pmetric.NumberDataPointValueTypeDouble:
		return nil
	case pmetric.NumberDataPointValueTypeInt:
		return nil
	}
	return &ValueMissingError{MetricName: dp.metric.Name(), ValueType: dp.ValueType()}
}

func (dp Number) Value() (pcommon.Value, error) {
	switch dp.ValueType() {
	case pmetric.NumberDataPointValueTypeDouble:
		value := dp.DoubleValue()
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return pcommon.Value{}, fmt.Errorf("invalid double value in number data point %q, either NaN or Inf", dp.metric.Name())
		}
		return pcommon.NewValueDouble(value), nil
	case pmetric.NumberDataPointValueTypeInt:
		return pcommon.NewValueInt(dp.IntValue()), nil
	}
	return pcommon.Value{}, fmt.Errorf("invalid number data point %q, wrong ValueType %s", dp.metric.Name(), dp.ValueType())
}

func (dp Number) DynamicTemplate(metric pmetric.Metric, mode DynamicTemplateMode) string {
	if mode == DynamicTemplateModeECS {
		return "double_metrics"
	}

	switch metric.Type() {
	case pmetric.MetricTypeSum:
		sum := metric.Sum()
		isCounter := sum.IsMonotonic()
		switch dp.ValueType() {
		case pmetric.NumberDataPointValueTypeDouble:
			if isCounter {
				return "counter_double"
			}
			return "gauge_double"
		case pmetric.NumberDataPointValueTypeInt:
			if isCounter {
				return "counter_long"
			}
			return "gauge_long"
		default:
			return "" // NumberDataPointValueTypeEmpty should already be discarded in numberToValue
		}
	case pmetric.MetricTypeGauge:
		switch dp.ValueType() {
		case pmetric.NumberDataPointValueTypeDouble:
			return "gauge_double"
		case pmetric.NumberDataPointValueTypeInt:
			return "gauge_long"
		default:
			return "" // NumberDataPointValueTypeEmpty should already be discarded in numberToValue
		}
	default:
		return ""
	}
}

func (dp Number) DynamicTemplateParams(_ pmetric.Metric, mode DynamicTemplateMode) DynamicTemplateParam {
	if mode == DynamicTemplateModeECS {
		return nil
	}

	unit := dp.Metric().Unit()
	if unit == "" {
		return nil
	}
	return unitParams(unit)
}

func (dp Number) Temporality() string {
	if dp.metric.Type() != pmetric.MetricTypeSum {
		return ""
	}
	switch dp.metric.Sum().AggregationTemporality() {
	case pmetric.AggregationTemporalityCumulative:
		return "cumulative"
	case pmetric.AggregationTemporalityDelta:
		return "delta"
	default:
		return ""
	}
}

func (Number) DocCount() uint64 {
	return 1
}

func (dp Number) Metric() pmetric.Metric {
	return dp.metric
}
