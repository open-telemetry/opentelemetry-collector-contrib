// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusrelabelprocessor

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfigRejectsInvalidRules(t *testing.T) {
	for _, tc := range []struct {
		name string
		rule map[string]any
	}{
		{name: "null"},
		{name: "unknown field", rule: map[string]any{"wrong_field": "value"}},
		{name: "missing target", rule: map[string]any{"action": "replace"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{MetricRelabelConfigs: []map[string]any{tc.rule}}
			require.ErrorContains(t, cfg.Validate(), "metric_relabel_configs")
		})
	}
}
