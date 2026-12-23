// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package processesscraper

import (
	"testing"

	"github.com/shirou/gopsutil/v4/process"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePsStates(t *testing.T) {
	out := []byte("Ss  \nR+\n  S\nU\nIs\nT\nZ\nX\n\n")
	want := []string{
		process.Sleep,
		process.Running,
		process.Sleep,
		process.Blocked,
		process.Idle,
		process.Stop,
		process.Zombie,
		process.UnknownState,
	}

	procs := parsePsStates(out)
	require.Len(t, procs, len(want))
	for i, p := range procs {
		status, err := p.Status()
		require.NoError(t, err)
		assert.Equal(t, []string{want[i]}, status)
	}

	assert.Empty(t, parsePsStates(nil))
}
