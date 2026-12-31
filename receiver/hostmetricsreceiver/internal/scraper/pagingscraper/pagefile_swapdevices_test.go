// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build freebsd || openbsd || netbsd || solaris

package pagingscraper

import (
	"fmt"
	"os/exec"
	"runtime"
	"testing"

	"github.com/shirou/gopsutil/v4/mem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPageFileStatsFromSwapDevices(t *testing.T) {
	t.Run("devices", func(t *testing.T) {
		stats, err := pageFileStatsFromSwapDevices([]*mem.SwapDevice{
			{Name: "/dev/sd0b", UsedBytes: 750, FreeBytes: 250},
			{Name: "/swapfile", UsedBytes: 0, FreeBytes: 500},
			{Name: "/empty", UsedBytes: 0, FreeBytes: 0},
			{Name: "Total", UsedBytes: 750, FreeBytes: 750},
		}, nil)
		require.NoError(t, err)
		assert.Equal(t, []*pageFileStats{
			{deviceName: "/dev/sd0b", usedBytes: 750, freeBytes: 250, totalBytes: 1000},
			{deviceName: "/swapfile", usedBytes: 0, freeBytes: 500, totalBytes: 500},
		}, stats)
	})

	t.Run("exit code 1", func(t *testing.T) {
		stats, err := pageFileStatsFromSwapDevices(nil, fmt.Errorf("wrapped: %w", exec.Command("/bin/sh", "-c", "exit 1").Run()))
		assert.Empty(t, stats)
		if runtime.GOOS == "freebsd" {
			require.ErrorContains(t, err, "exit status 1")
		} else {
			require.NoError(t, err)
		}
	})

	t.Run("no swap devices", func(t *testing.T) {
		stats, err := pageFileStatsFromSwapDevices(nil, nil)
		require.NoError(t, err)
		assert.Empty(t, stats)
	})

	t.Run("command fails", func(t *testing.T) {
		_, err := pageFileStatsFromSwapDevices(nil, fmt.Errorf("wrapped: %w", exec.Command("/bin/sh", "-c", "exit 2").Run()))
		require.ErrorContains(t, err, "exit status 2")
	})

	t.Run("command not found", func(t *testing.T) {
		_, err := pageFileStatsFromSwapDevices(nil, exec.ErrNotFound)
		require.ErrorIs(t, err, exec.ErrNotFound)
	})
}
