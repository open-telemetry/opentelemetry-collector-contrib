// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package sqlserverreceiver

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestReadTimeoutOr(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	require.Zero(t, cfg.ControllerConfig.Timeout)
	require.Equal(t, time.Minute, readTimeoutOr(cfg, time.Minute), "no scrape timeout: use the fallback")

	cfg.ControllerConfig.Timeout = 5 * time.Second
	require.Equal(t, 5*time.Second, readTimeoutOr(cfg, time.Minute), "an explicit scrape timeout wins")
}
