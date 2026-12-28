// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package nfsscraper

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/shirou/gopsutil/v4/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/scraper/scrapertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/gopsutilenv"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/nfsscraper/internal/metadata"
)

// Statistics files as they are seen through PID 1 of a procfs and through its net link. They
// differ in their counts, so a test can tell which of the two was read.
const (
	viaPID1NfsStats  = "net 0 0 0 0\nrpc 4242 0 4242\n"
	viaPID1NfsdStats = "fh 5 0 0 0 0\nrpc 77 0 0 0 0\n"
	viaNetNfsStats   = "net 0 0 0 0\nrpc 11 0 11\n"
	viaNetNfsdStats  = "fh 0 0 0 0 0\nrpc 22 0 0 0 0\n"
)

// writeProcFile creates the file rel, and the directories that lead to it, in a stand-in for procfs.
func writeProcFile(t *testing.T, procDir, rel, content string) {
	t.Helper()
	path := filepath.Join(procDir, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestRPCStatsPaths(t *testing.T) {
	tests := []struct {
		name string
		// HOST_PROC as the receiver hands it to its scrapers when root_path is set.
		hostProcInContext string
		// HOST_PROC in the environment of the Collector.
		hostProcInEnv string
		expected      []string
	}{
		{
			name:     "default procfs",
			expected: []string{"/proc/net/rpc/nfs"},
		},
		{
			name:              "root_path",
			hostProcInContext: "/hostfs/proc",
			expected:          []string{"/hostfs/proc/1/net/rpc/nfs", "/hostfs/proc/net/rpc/nfs"},
		},
		{
			name:          "HOST_PROC",
			hostProcInEnv: "/host/proc",
			expected:      []string{"/host/proc/1/net/rpc/nfs", "/host/proc/net/rpc/nfs"},
		},
		{
			name:          "HOST_PROC names the default procfs",
			hostProcInEnv: "/proc/",
			expected:      []string{"/proc/net/rpc/nfs"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv(string(common.HostProcEnvKey), test.hostProcInEnv)
			ctx := t.Context()
			if test.hostProcInContext != "" {
				ctx = context.WithValue(ctx, common.EnvKey, common.EnvMap{common.HostProcEnvKey: test.hostProcInContext})
			}

			assert.Equal(t, test.expected, rpcStatsPaths(ctx, nfsStatsFileName))
		})
	}
}

func TestGetOSStatsRelocatedProcfs(t *testing.T) {
	tests := []struct {
		name string
		// Files in the stand-in for procfs: path below it, and content.
		files map[string]string
		// The good RPC counts of the files that are expected to be read, or noStats.
		expectedNfsRPCCount  uint64
		expectedNfsdRPCCount uint64
		noStats              bool
	}{
		{
			name: "statistics seen through PID 1 are preferred",
			files: map[string]string{
				"1/net/rpc/nfs":  viaPID1NfsStats,
				"1/net/rpc/nfsd": viaPID1NfsdStats,
				"net/rpc/nfs":    viaNetNfsStats,
				"net/rpc/nfsd":   viaNetNfsdStats,
			},
			expectedNfsRPCCount:  4242,
			expectedNfsdRPCCount: 77,
		},
		{
			name: "falls back when PID 1 has no statistics files",
			files: map[string]string{
				"net/rpc/nfs":  viaNetNfsStats,
				"net/rpc/nfsd": viaNetNfsdStats,
			},
			expectedNfsRPCCount:  11,
			expectedNfsdRPCCount: 22,
		},
		{
			name: "falls back when the path through PID 1 cannot be opened",
			files: map[string]string{
				// A file where the directory of PID 1 is expected: opening anything below it fails.
				"1":            "",
				"net/rpc/nfs":  viaNetNfsStats,
				"net/rpc/nfsd": viaNetNfsdStats,
			},
			expectedNfsRPCCount:  11,
			expectedNfsdRPCCount: 22,
		},
		{
			name:    "no statistics files",
			noStats: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			procDir := t.TempDir()
			for rel, content := range test.files {
				writeProcFile(t, procDir, rel, content)
			}
			ctx := context.WithValue(t.Context(), common.EnvKey, common.EnvMap{common.HostProcEnvKey: procDir})

			nfs, err := getOSNfsStats(ctx)
			require.NoError(t, err)
			nfsd, err := getOSNfsdStats(ctx)
			require.NoError(t, err)

			if test.noStats {
				assert.Nil(t, nfs)
				assert.Nil(t, nfsd)
				return
			}

			require.NotNil(t, nfs)
			require.NotNil(t, nfs.nfsRPCStats)
			assert.Equal(t, test.expectedNfsRPCCount, nfs.nfsRPCStats.rpcCount)

			require.NotNil(t, nfsd)
			require.NotNil(t, nfsd.nfsdRPCStats)
			assert.Equal(t, test.expectedNfsdRPCCount, nfsd.nfsdRPCStats.rpcCount)
		})
	}
}

func TestScrapeWithRootPath(t *testing.T) {
	rootPath := t.TempDir()
	procDir := filepath.Join(rootPath, "proc")
	writeProcFile(t, procDir, "1/net/rpc/nfs", viaPID1NfsStats)
	writeProcFile(t, procDir, "1/net/rpc/nfsd", viaPID1NfsdStats)
	writeProcFile(t, procDir, "net/rpc/nfs", viaNetNfsStats)
	writeProcFile(t, procDir, "net/rpc/nfsd", viaNetNfsdStats)

	// The receiver turns root_path into this context for every call of a scraper.
	t.Setenv(string(common.HostProcEnvKey), "")
	require.NoError(t, os.Unsetenv(string(common.HostProcEnvKey)))
	ctx := context.WithValue(t.Context(), common.EnvKey, gopsutilenv.SetGoPsutilEnvVars(rootPath))

	scraper := newNfsScraper(scrapertest.NewNopSettings(metadata.Type), &Config{
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	})
	require.NoError(t, scraper.start(ctx, componenttest.NewNopHost()))

	md, err := scraper.scrape(ctx)
	require.NoError(t, err)

	assertMetric(t, md, "nfs.client.rpc.count", 4242, pcommon.NewMap())
	assertMetric(t, md, "nfs.server.fh.stale.count", 5, pcommon.NewMap())
}
