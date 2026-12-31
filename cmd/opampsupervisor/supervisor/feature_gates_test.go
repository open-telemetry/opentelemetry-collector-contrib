// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
)

const featureGateOutputFileEnv = "OTEL_SUPERVISOR_TEST_FEATURE_GATE_OUTPUT_FILE"

func TestSupervisorGetFeatureGates(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		supports bool
	}{
		{
			name:     "supported gate",
			output:   "Name Description\nservice.AllowNoPipelines Allows pipelines to be omitted\n",
			supports: true,
		},
		{
			name:   "unsupported gate",
			output: "Name Description\nservice.OtherFeature Another feature\n",
		},
		{
			name: "empty output",
		},
		{
			name:   "header only",
			output: "Name Description\n",
		},
		{
			name:     "CRLF line endings",
			output:   "Name Description\r\nservice.AllowNoPipelines Allows pipelines to be omitted\r\n",
			supports: true,
		},
		{
			name:     "no trailing newline",
			output:   "Name Description\nservice.AllowNoPipelines Allows pipelines to be omitted",
			supports: true,
		},
		{
			name:     "gate without trailing space",
			output:   "Name Description\nservice.AllowNoPipelines",
			supports: true,
		},
		{
			name:     "line longer than 64KiB before supported gate",
			output:   "Name Description\n" + strings.Repeat("x", 70<<10) + " description\nservice.AllowNoPipelines Allows pipelines to be omitted\n",
			supports: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newFeatureGateTestSupervisor(t, tt.output)

			require.NoError(t, s.getFeatureGates())
			assert.Equal(t, tt.supports, s.isFeatureGateSupported(AllowNoPipelinesFeatureGate))
		})
	}
}

func TestSupervisorGetFeatureGatesRejectsOversizedOutput(t *testing.T) {
	s := newFeatureGateTestSupervisor(t, strings.Repeat("x", (1<<20)+1))

	err := s.getFeatureGates()
	require.ErrorIs(t, err, boundedio.ErrTooLarge)
}

func newFeatureGateTestSupervisor(t *testing.T, output string) *Supervisor {
	t.Helper()

	outputFile := filepath.Join(t.TempDir(), "featuregate.out")
	require.NoError(t, os.WriteFile(outputFile, []byte(output), 0o600))

	cfg := config.DefaultSupervisor()
	cfg.Storage.Directory = t.TempDir()
	cfg.Agent.Executable = os.Args[0]
	cfg.Agent.Env = map[string]string{
		supervisorRestartHelperEnv: "opamp",
		featureGateOutputFileEnv:   outputFile,
	}

	return &Supervisor{
		config:            cfg,
		telemetrySettings: newNopTelemetrySettings(),
		featureGates:      map[string]struct{}{},
	}
}
