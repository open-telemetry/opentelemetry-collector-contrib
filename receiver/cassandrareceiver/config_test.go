// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cassandrareceiver

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name  string
		cfg   Config
		valid bool
	}{
		{name: "valid", cfg: Config{Nodes: []string{"localhost"}, CQL: CQLConfig{Port: 9042}}, valid: true},
		{name: "missing nodes", cfg: Config{CQL: CQLConfig{Port: 9042}}},
		{name: "invalid port", cfg: Config{Nodes: []string{"localhost"}, CQL: CQLConfig{Port: 70000}}},
		{name: "invalid node", cfg: Config{Nodes: []string{"bad host"}, CQL: CQLConfig{Port: 9042}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
