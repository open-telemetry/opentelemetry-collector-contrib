// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package faro

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
)

func TestStableFeatureGatesStayRegistered(t *testing.T) {
	for _, id := range []string{
		"pkg.translator.faro.EmitV1DeploymentEnvironmentConventions",
		"pkg.translator.faro.DontEmitV0DeploymentEnvironmentConventions",
	} {
		require.NoError(t, featuregate.GlobalRegistry().Set(id, true))
		require.ErrorContains(t, featuregate.GlobalRegistry().Set(id, false), "is stable, can not be disabled")
	}
}
