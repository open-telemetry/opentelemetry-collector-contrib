// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package ackextension

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
)

func TestFactory(t *testing.T) {
	f := NewFactory()
	expectType := component.MustNewType("ack")
	require.Equal(t, expectType, f.Type())

	cfg := f.CreateDefaultConfig().(*Config)
	require.Equal(t, defaultStorageType, cfg.StorageID)
	require.Equal(t, defaultMaxNumPendingAcksPerPartition, cfg.MaxNumPendingAcksPerPartition)
	require.Equal(t, defaultMaxNumPartition, cfg.MaxNumPartition)
}

func TestFactoryRejectsInvalidCacheLimits(t *testing.T) {
	for _, tc := range []struct {
		name       string
		partitions uint64
		pending    uint64
		field      string
	}{
		{"zero partitions", 0, 1, "max_number_of_partition"},
		{"too many partitions", uint64(math.MaxInt) + 1, 1, "max_number_of_partition"},
		{"zero pending acknowledgments", 1, 0, "max_number_of_pending_acks_per_partition"},
		{"too many pending acknowledgments", 1, uint64(math.MaxInt) + 1, "max_number_of_pending_acks_per_partition"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			factory := NewFactory()
			settings := extension.Settings{ID: component.NewID(factory.Type())}
			ext, err := factory.Create(t.Context(), settings, &Config{
				MaxNumPartition:               tc.partitions,
				MaxNumPendingAcksPerPartition: tc.pending,
			})
			require.ErrorContains(t, err, tc.field+" must be between")
			require.Nil(t, ext)
		})
	}
}
