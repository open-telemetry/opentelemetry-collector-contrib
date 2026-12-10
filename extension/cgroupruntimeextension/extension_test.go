// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cgroupruntimeextension

import (
	"errors"
	"math"
	"runtime/debug"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimMachineGun/automemlimit/memlimit"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/extensiontest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/cgroupruntimeextension/internal/metadata"
)

func TestExtension(t *testing.T) {
	tests := []struct {
		name          string
		config        *Config
		expectedCalls int
	}{
		{
			name: "all enabled",
			config: &Config{
				GoMaxProcs: GoMaxProcsConfig{
					Enabled: true,
				},
				GoMemLimit: GoMemLimitConfig{
					Enabled: true,
					Ratio:   0.5,
				},
			},
			expectedCalls: 4,
		},
		{
			name: "everything disabled",
			config: &Config{
				GoMaxProcs: GoMaxProcsConfig{
					Enabled: false,
				},
				GoMemLimit: GoMemLimitConfig{
					Enabled: false,
				},
			},
			expectedCalls: 0,
		},
		{
			name: "memory limit with refresh interval",
			config: &Config{
				GoMaxProcs: GoMaxProcsConfig{
					Enabled: false,
				},
				GoMemLimit: GoMemLimitConfig{
					Enabled:         true,
					Ratio:           0.8,
					RefreshInterval: 15 * time.Second,
				},
			},
			expectedCalls: 2,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			allCalls := 0
			var _err error
			maxProcsSetterMock := func() (undoFunc, error) {
				allCalls++
				return func() { allCalls++ }, _err
			}
			memLimitSetterMock := func(_ float64) (undoFunc, error) {
				allCalls++
				return func() { allCalls++ }, _err
			}
			settings := extensiontest.NewNopSettings(extensiontest.NopType)
			cg := newCgroupRuntime(test.config, settings.Logger, maxProcsSetterMock, memLimitSetterMock)
			ctx := t.Context()

			err := cg.Start(ctx, componenttest.NewNopHost())
			require.NoError(t, err)

			require.NoError(t, cg.Shutdown(ctx))
			require.Equal(t, test.expectedCalls, allCalls)
		})
	}
}

func TestMemLimitRestoredOnShutdown(t *testing.T) {
	limit, err := memlimit.FromCgroup()
	if errors.Is(err, memlimit.ErrNoLimit) {
		limit = math.MaxInt64
	} else if err != nil {
		t.Skipf("requires readable cgroup memory limits: %v", err)
	}
	startupLimit := int64(min(limit, math.MaxInt64))

	const mebibyte = 1 << 20
	originalLimit := int64(64 * mebibyte)
	if originalLimit == startupLimit {
		originalLimit += mebibyte
	}
	previousLimit := debug.SetMemoryLimit(originalLimit)
	t.Cleanup(func() { debug.SetMemoryLimit(previousLimit) })
	t.Setenv("GOMEMLIMIT", "")
	t.Setenv("AUTOMEMLIMIT", "1")

	ctx := t.Context()
	factory := NewFactory()
	cfg := &Config{GoMemLimit: GoMemLimitConfig{Enabled: true, Ratio: 1}}
	ext, err := factory.Create(ctx, extensiontest.NewNopSettings(metadata.Type), cfg)
	require.NoError(t, err)
	require.NoError(t, ext.Start(ctx, componenttest.NewNopHost()))
	appliedLimit := debug.SetMemoryLimit(-1)
	require.NoError(t, ext.Shutdown(ctx))
	require.Equal(t, startupLimit, appliedLimit, "GOMEMLIMIT after startup")
	require.Equal(t, originalLimit, debug.SetMemoryLimit(-1), "GOMEMLIMIT after shutdown")
}

func TestMemLimitRefreshStopsOnShutdown(t *testing.T) {
	var memLimitCalls atomic.Int64

	config := &Config{
		GoMaxProcs: GoMaxProcsConfig{Enabled: false},
		GoMemLimit: GoMemLimitConfig{
			Enabled:         true,
			Ratio:           0.8,
			RefreshInterval: 10 * time.Millisecond,
		},
	}

	maxProcsSetterMock := func() (undoFunc, error) {
		return func() {}, nil
	}
	memLimitSetterMock := func(_ float64) (undoFunc, error) {
		memLimitCalls.Add(1)
		return func() {}, nil
	}

	settings := extensiontest.NewNopSettings(extensiontest.NopType)
	cg := newCgroupRuntime(config, settings.Logger, maxProcsSetterMock, memLimitSetterMock)
	ctx := t.Context()

	require.NoError(t, cg.Start(ctx, componenttest.NewNopHost()))
	require.Eventually(t, func() bool {
		// one call happens at startup; second verifies ticker-based refresh is active.
		return memLimitCalls.Load() >= 2
	}, 500*time.Millisecond, 10*time.Millisecond)

	require.NoError(t, cg.Shutdown(ctx))

	callsAfterShutdown := memLimitCalls.Load()
	time.Sleep(50 * time.Millisecond)
	require.Equal(t, callsAfterShutdown, memLimitCalls.Load())
}
