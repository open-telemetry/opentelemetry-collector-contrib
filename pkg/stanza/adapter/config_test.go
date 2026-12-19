// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package adapter

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"

	_ "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/parser/regex" // Register regex_parser for config decoding.
)

func TestMarshalFlatConfigOperators(t *testing.T) {
	t.Parallel()

	const pattern = `^(?P<time>\d{4}-\d{2}-\d{2}) (?P<level>\w+) (?P<message>.*)$`
	raw := confmap.NewFromStringMap(map[string]any{
		"operators": []any{map[string]any{
			"type":     "regex_parser",
			"regex":    pattern,
			"severity": map[string]any{"parse_from": "attributes.level"},
			"timestamp": map[string]any{
				"parse_from": "attributes.time",
				"layout":     "%Y-%m-%d",
			},
		}},
	})
	var cfg BaseConfig
	require.NoError(t, raw.Unmarshal(&cfg))

	effective := confmap.New()
	require.NoError(t, effective.Marshal(&cfg))
	operators, ok := effective.Get("operators").([]any)
	require.True(t, ok)
	require.Len(t, operators, 1)
	operatorConfig, ok := operators[0].(map[string]any)
	require.True(t, ok)
	require.Subset(t, operatorConfig, map[string]any{"type": "regex_parser", "regex": pattern})
	require.Contains(t, operatorConfig, "severity")
	require.Contains(t, operatorConfig, "timestamp")
	require.NotContains(t, operatorConfig, "builder")
}
