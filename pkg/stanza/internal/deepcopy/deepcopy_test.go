// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package deepcopy

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestValue(t *testing.T) {
	newValue := func() any {
		return map[string]any{
			"map":     map[string]any{"key": "original"},
			"slice":   []any{map[string]any{"key": "original"}, []any{"original"}},
			"string":  "original",
			"int64":   int64(1),
			"float64": 1.5,
			"bool":    true,
			"bytes":   []byte("original"),
			"strings": []string{"original"},
			"time":    time.Unix(1586632809, 0),
			"nil":     nil,
		}
	}

	original := newValue()
	copied := Value(original)
	require.Equal(t, original, copied)

	copiedMap := copied.(map[string]any)
	copiedMap["new"] = "changed"
	copiedMap["map"].(map[string]any)["key"] = "changed"
	copiedMap["slice"].([]any)[0].(map[string]any)["key"] = "changed"
	copiedMap["slice"].([]any)[1].([]any)[0] = "changed"
	require.Equal(t, newValue(), original)
}

func TestValueNil(t *testing.T) {
	require.Nil(t, Value(nil))
}
