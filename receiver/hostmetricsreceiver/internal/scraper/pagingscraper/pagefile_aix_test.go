// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build aix

package pagingscraper

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPageFileStatsFromSwap(t *testing.T) {
	t.Run("paging space available", func(t *testing.T) {
		stats, err := pageFileStatsFromSwap(1000, 250)
		require.NoError(t, err)
		require.Len(t, stats, 1)
		assert.Equal(t, &pageFileStats{
			usedBytes:  750,
			freeBytes:  250,
			totalBytes: 1000,
		}, stats[0])
		assert.Nil(t, stats[0].cachedBytes)
	})

	t.Run("no paging space", func(t *testing.T) {
		stats, err := pageFileStatsFromSwap(0, 0)
		require.NoError(t, err)
		assert.Empty(t, stats)
	})

	t.Run("free exceeds total", func(t *testing.T) {
		stats, err := pageFileStatsFromSwap(100, 101)
		require.Nil(t, stats)
		require.EqualError(t, err, "swap free bytes (101) exceed total bytes (100)")
	})
}
