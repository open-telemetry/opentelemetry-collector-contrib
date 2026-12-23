// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/aggregateutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/ottlmetric"
)

func TestAggregateExponentialHistogramPreservesInputOnError(t *testing.T) {
	for _, name := range []string{"attributes", "attribute value"} {
		t.Run(name, func(t *testing.T) {
			m := pmetric.NewMetric()
			dps := m.SetEmptyExponentialHistogram().DataPoints()
			for i, offset := range []int32{-1, math.MaxInt32} {
				p := dps.AppendEmpty()
				p.SetCount(1)
				p.SetScale(22)
				p.Attributes().PutStr("key", []string{"a", "b"}[i])
				p.Positive().SetOffset(offset)
				p.Positive().BucketCounts().Append(1)
			}
			before := pmetric.NewMetric()
			m.CopyTo(before)
			var fn ottl.ExprFunc[*ottlmetric.TransformContext]
			var err error
			if name == "attributes" {
				fn, err = AggregateOnAttributes(aggregateutil.Sum, ottl.NewTestingOptional([]string{}))
			} else {
				fn, err = AggregateOnAttributeValue(aggregateutil.Sum, "key", []string{"a", "b"}, "combined")
			}
			require.NoError(t, err)
			ctx := ottlmetric.NewTransformContext(pmetric.NewResourceMetrics(), pmetric.NewScopeMetrics(), m)
			t.Cleanup(ctx.Close)
			_, err = fn(t.Context(), ctx)
			require.ErrorContains(t, err, "exceeds budget")
			require.Equal(t, before, m)
		})
	}
}
