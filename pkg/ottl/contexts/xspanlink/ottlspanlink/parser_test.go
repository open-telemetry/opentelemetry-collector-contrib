// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ottlspanlink

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/featuregate"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/internal/metadata"
)

func setExperimentalContextGate(t *testing.T, enabled bool) {
	gate := metadata.PkgOttlContextsEnableExperimentalFeatureGate
	original := gate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
	t.Cleanup(func() { require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), original)) })
}

func Test_NewParser_experimentalContextFeatureGate(t *testing.T) {
	newParser := func(t *testing.T, opts ...ottl.Option[*TransformContext]) ottl.Parser[*TransformContext] {
		p, err := NewParser(nil, componenttest.NewNopTelemetrySettings(), opts...)
		require.NoError(t, err)
		return p
	}

	t.Run("disabled", func(t *testing.T) {
		setExperimentalContextGate(t, false)
		p := newParser(t)

		_, err := p.ParseCondition(`trace_state == "a"`)
		assert.ErrorContains(t, err, `context "spanlink" is experimental and requires the `+"`"+metadata.PkgOttlContextsEnableExperimentalFeatureGate.ID()+"`"+` feature gate to be enabled`)
		_, err = p.ParseValueExpression(`trace_state`)
		assert.ErrorContains(t, err, "is experimental")
	})

	t.Run("disabled cannot be bypassed by caller options", func(t *testing.T) {
		setExperimentalContextGate(t, false)
		p := newParser(t, ottl.WithPathContextNames[*TransformContext]([]string{ContextName}))

		_, err := p.ParseCondition(`spanlink.trace_state == "a"`)
		assert.ErrorContains(t, err, "is experimental")
	})

	t.Run("enabled", func(t *testing.T) {
		setExperimentalContextGate(t, true)
		p := newParser(t)

		_, err := p.ParseCondition(`trace_state == "a"`)
		require.NoError(t, err)
	})
}
