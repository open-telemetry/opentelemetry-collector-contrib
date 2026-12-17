// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package zipkin

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/pdata/pcommon"
)

func TestSetParsedValue(t *testing.T) {
	hugeFloat := "1" + strings.Repeat("0", 400) + ".5"
	tests := []struct {
		name  string
		value string
		want  any
	}{
		{name: "int", value: "42", want: int64(42)},
		{name: "largest int", value: "9223372036854775807", want: int64(9223372036854775807)},
		{name: "int too large", value: "9223372036854775808", want: "9223372036854775808"},
		{name: "int too small", value: "-9223372036854775809", want: "-9223372036854775809"},
		{name: "float", value: "1.5", want: 1.5},
		{name: "float too large", value: hugeFloat, want: hugeFloat},
		{name: "bool", value: "true", want: true},
		{name: "string", value: "hello", want: "hello"},
		{name: "empty", value: "", want: ""},
		{name: "array", value: "[1]", want: "[1]"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pcommon.NewValueEmpty()
			SetParsedValue(tt.value, got)
			assert.Equal(t, tt.want, got.AsRaw())
		})
	}
}
