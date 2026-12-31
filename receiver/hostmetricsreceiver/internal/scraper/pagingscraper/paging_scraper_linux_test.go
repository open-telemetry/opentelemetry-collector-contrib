// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package pagingscraper

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScrape_LinuxPagingCounts(t *testing.T) {
	// pgpgin and pgpgout are in KiB, pswpin and pswpout in pages, and the fault counters are counts.
	pageKiB := os.Getpagesize() / 1024
	vmstat := fmt.Sprintf("pgpgin %d\npgpgout %d\npswpin 3\npswpout 4\npgfault 107\npgmajfault 7\n", 5*pageKiB, 6*pageKiB)
	procDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(procDir, "vmstat"), []byte(vmstat), 0o600))
	t.Setenv("HOST_PROC", procDir)

	assertPagingCounts(t, nil, map[string]int64{
		"system.paging.operations/major/page_in":  3,
		"system.paging.operations/major/page_out": 4,
		"system.paging.operations/minor/page_in":  5,
		"system.paging.operations/minor/page_out": 6,
		"system.paging.faults/major":              7,
		"system.paging.faults/minor":              100,
	})
}
