// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package aggregator

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func TestSumDP(t *testing.T) {
	tests := []struct {
		name          string
		initialDouble bool
		values        []any
		want          any
	}{
		{
			name:   "int only",
			values: []any{int64(10), int64(20), int64(-5)},
			want:   int64(25),
		},
		{
			name:          "double only",
			initialDouble: true,
			values:        []any{10.5, 20.25, -5.5},
			want:          25.25,
		},
		{
			name:   "int then double",
			values: []any{int64(10), 2.5},
			want:   12.5,
		},
		{
			name:          "double then int",
			initialDouble: true,
			values:        []any{2.5, int64(10)},
			want:          12.5,
		},
		{
			name:   "interleaved",
			values: []any{int64(5), 1.5, int64(10), 3.5},
			want:   20.0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := pcommon.NewMap()
			attrs.PutStr("key", "val")
			dp := newSumDP(attrs, tt.initialDouble)

			for _, value := range tt.values {
				switch value := value.(type) {
				case int64:
					dp.AggregateInt(value)
				case float64:
					dp.AggregateDouble(value)
				default:
					t.Fatalf("unsupported test value type %T", value)
				}
			}

			dest := pmetric.NewNumberDataPoint()
			now := time.Now()
			dp.Copy(now, dest)

			switch want := tt.want.(type) {
			case int64:
				assert.Equal(t, pmetric.NumberDataPointValueTypeInt, dest.ValueType())
				assert.Equal(t, want, dest.IntValue())
			case float64:
				assert.Equal(t, pmetric.NumberDataPointValueTypeDouble, dest.ValueType())
				assert.Equal(t, want, dest.DoubleValue())
			default:
				t.Fatalf("unsupported expected value type %T", want)
			}

			assert.Equal(t, pcommon.NewTimestampFromTime(now), dest.Timestamp())
			value, ok := dest.Attributes().Get("key")
			assert.True(t, ok)
			assert.Equal(t, "val", value.Str())
		})
	}
}
