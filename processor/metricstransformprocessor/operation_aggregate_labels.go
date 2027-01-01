// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metricstransformprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/metricstransformprocessor"

import (
	"fmt"

	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/aggregateutil"
)

// aggregateLabelsOp aggregates points that have the labels excluded in label_set
func aggregateLabelsOp(metric pmetric.Metric, attributes []string, aggrType aggregateutil.AggregationType) error {
	if metric.Type() == pmetric.MetricTypeSummary {
		return fmt.Errorf("aggregate_labels is not supported for Summary metrics: %v", metric.Name())
	}
	return aggregateutil.AggregateMetric(metric, aggrType, func(input pmetric.Metric) {
		aggregateutil.FilterAttrs(input, attributes)
	})
}
