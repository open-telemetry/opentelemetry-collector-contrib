// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cassandrareceiver

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveEndpoint(t *testing.T) {
	resolved, err := resolveEndpoint("cassandra.example:9042")
	require.NoError(t, err)
	require.Equal(t, "cassandra.example", resolved.address)
	require.Equal(t, int64(9042), resolved.port)
	require.Equal(t, "cassandra.example:9042", resolved.seed)
}

func TestNewServiceInstanceID(t *testing.T) {
	require.Equal(t, newServiceInstanceID("cassandra.example:9042"), newServiceInstanceID("cassandra.example:9042"))
	require.NotEqual(t, newServiceInstanceID("cassandra.example:9042"), newServiceInstanceID("cassandra.example:9043"))
}
