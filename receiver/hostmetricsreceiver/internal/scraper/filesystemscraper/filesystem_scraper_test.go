// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filesystemscraper

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/common"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/collector/scraper/scrapertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter/filterset"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/filesystemscraper/internal/metadata"
)

func TestScrape(t *testing.T) {
	type testCase struct {
		name                     string
		config                   Config
		rootPath                 string
		osEnv                    map[common.EnvKeyType]string
		bootTimeFunc             func(context.Context) (uint64, error)
		partitionsFunc           func(context.Context, bool) ([]disk.PartitionStat, error)
		usageFunc                func(context.Context, string) (*disk.UsageStat, error)
		expectMetrics            bool
		expectedDeviceDataPoints int
		expectedDeviceAttributes []map[string]pcommon.Value
		newErrRegex              string
		initializationErr        string
		expectedErr              string
		failedMetricsLen         *int
		continueOnErr            bool
	}

	testCases := []testCase{
		{
			name:          "Standard",
			config:        Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()},
			expectMetrics: true,
		},
		{
			name: "Include single device filter",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeDevices:       DeviceMatchConfig{filterset.Config{MatchType: "strict"}, []string{"a"}},
			},
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) {
				return []disk.PartitionStat{{Device: "a"}, {Device: "b"}}, nil
			},
			usageFunc: func(context.Context, string) (*disk.UsageStat, error) {
				return &disk.UsageStat{}, nil
			},
			expectMetrics:            true,
			expectedDeviceDataPoints: 1,
		},
		{
			name: "Include Device Filter that matches nothing",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeDevices:       DeviceMatchConfig{filterset.Config{MatchType: "strict"}, []string{"@*^#&*$^#)"}},
			},
			expectMetrics: false,
		},
		{
			name: "Include device filtering that includes virtual partitions",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeVirtualFS:     true,
				IncludeFSTypes:       FSTypeMatchConfig{Config: filterset.Config{MatchType: filterset.Strict}, FSTypes: []string{"tmpfs"}},
			},
			partitionsFunc: func(_ context.Context, includeVirtual bool) (partitions []disk.PartitionStat, err error) {
				partitions = append(partitions, disk.PartitionStat{Device: "root-device", Fstype: "ext4"})
				if includeVirtual {
					partitions = append(partitions, disk.PartitionStat{Device: "shm", Fstype: "tmpfs"})
				}
				return partitions, err
			},
			usageFunc: func(context.Context, string) (*disk.UsageStat, error) {
				return &disk.UsageStat{}, nil
			},
			expectMetrics:            true,
			expectedDeviceDataPoints: 1,
		},
		{
			name: "Include filter with devices, filesystem type and mount points",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeDevices: DeviceMatchConfig{
					Config: filterset.Config{
						MatchType: filterset.Strict,
					},
					Devices: []string{"device_a", "device_b"},
				},
				ExcludeFSTypes: FSTypeMatchConfig{
					Config: filterset.Config{
						MatchType: filterset.Strict,
					},
					FSTypes: []string{"fs_type_b"},
				},
				ExcludeMountPoints: MountPointMatchConfig{
					Config: filterset.Config{
						MatchType: filterset.Strict,
					},
					MountPoints: []string{"mount_point_b", "mount_point_c"},
				},
			},
			usageFunc: func(context.Context, string) (*disk.UsageStat, error) {
				return &disk.UsageStat{
					Fstype: "fs_type_a",
				}, nil
			},
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) {
				return []disk.PartitionStat{
					{
						Device:     "device_a",
						Mountpoint: "mount_point_a",
						Fstype:     "fs_type_a",
					},
					{
						Device:     "device_a",
						Mountpoint: "mount_point_b",
						Fstype:     "fs_type_b",
					},
					{
						Device:     "device_b",
						Mountpoint: "mount_point_c",
						Fstype:     "fs_type_b",
					},
					{
						Device:     "device_b",
						Mountpoint: "mount_point_d",
						Fstype:     "fs_type_c",
					},
				}, nil
			},
			expectMetrics:            true,
			expectedDeviceDataPoints: 2,
			expectedDeviceAttributes: []map[string]pcommon.Value{
				{
					"device":     pcommon.NewValueStr("device_a"),
					"mountpoint": pcommon.NewValueStr("mount_point_a"),
					"type":       pcommon.NewValueStr("fs_type_a"),
					"mode":       pcommon.NewValueStr("unknown"),
				},
				{
					"device":     pcommon.NewValueStr("device_b"),
					"mountpoint": pcommon.NewValueStr("mount_point_d"),
					"type":       pcommon.NewValueStr("fs_type_c"),
					"mode":       pcommon.NewValueStr("unknown"),
				},
			},
		},
		{
			name: "RootPath at /hostfs",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
			},
			rootPath: filepath.Join("/", "hostfs"),
			usageFunc: func(_ context.Context, s string) (*disk.UsageStat, error) {
				if s != filepath.Join("/hostfs", "mount_point_a") {
					return nil, errors.New("mountpoint not translated according to RootPath")
				}
				return &disk.UsageStat{
					Fstype: "fs_type_a",
				}, nil
			},
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) {
				return []disk.PartitionStat{
					{
						Device:     "device_a",
						Mountpoint: "mount_point_a",
						Fstype:     "fs_type_a",
					},
				}, nil
			},
			expectMetrics:            true,
			expectedDeviceDataPoints: 1,
			expectedDeviceAttributes: []map[string]pcommon.Value{
				{
					"device":     pcommon.NewValueStr("device_a"),
					"mountpoint": pcommon.NewValueStr("mount_point_a"),
					"type":       pcommon.NewValueStr("fs_type_a"),
					"mode":       pcommon.NewValueStr("unknown"),
				},
			},
		},
		{
			name: "RootPath at /hostfs but HOST_PROC_MOUNTINFO is set",
			osEnv: map[common.EnvKeyType]string{
				common.HostProcMountinfo: "/proc/1/self",
			},
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
			},
			rootPath: filepath.Join("/", "hostfs"),
			usageFunc: func(_ context.Context, s string) (*disk.UsageStat, error) {
				if s != "mount_point_a" {
					return nil, errors.New("mountpoint translated according to RootPath")
				}
				return &disk.UsageStat{
					Fstype: "fs_type_a",
				}, nil
			},
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) {
				return []disk.PartitionStat{
					{
						Device:     "device_a",
						Mountpoint: "mount_point_a",
						Fstype:     "fs_type_a",
					},
				}, nil
			},
			expectMetrics:            true,
			expectedDeviceDataPoints: 1,
			expectedDeviceAttributes: []map[string]pcommon.Value{
				{
					"device":     pcommon.NewValueStr("device_a"),
					"mountpoint": pcommon.NewValueStr("mount_point_a"),
					"type":       pcommon.NewValueStr("fs_type_a"),
					"mode":       pcommon.NewValueStr("unknown"),
				},
			},
		},
		{
			name: "Invalid Include Device Filter",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeDevices:       DeviceMatchConfig{Devices: []string{"test"}},
			},
			newErrRegex: "^error creating include_devices filter:",
		},
		{
			name: "Invalid Exclude Device Filter",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ExcludeDevices:       DeviceMatchConfig{Devices: []string{"test"}},
			},
			newErrRegex: "^error creating exclude_devices filter:",
		},
		{
			name: "Invalid Include Filesystems Filter",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeFSTypes:       FSTypeMatchConfig{FSTypes: []string{"test"}},
			},
			newErrRegex: "^error creating include_fs_types filter:",
		},
		{
			name: "Invalid Exclude Filesystems Filter",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ExcludeFSTypes:       FSTypeMatchConfig{FSTypes: []string{"test"}},
			},
			newErrRegex: "^error creating exclude_fs_types filter:",
		},
		{
			name: "Invalid Include Mountpoints Filter",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeMountPoints:   MountPointMatchConfig{MountPoints: []string{"test"}},
			},
			newErrRegex: "^error creating include_mount_points filter:",
		},
		{
			name: "Invalid Exclude Mountpoints Filter",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				ExcludeMountPoints:   MountPointMatchConfig{MountPoints: []string{"test"}},
			},
			newErrRegex: "^error creating exclude_mount_points filter:",
		},
		{
			name:           "Partitions Error",
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) { return nil, errors.New("err1") },
			expectedErr:    "err1",
		},
		{
			name: "Partitions and error provided",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
				IncludeDevices: DeviceMatchConfig{
					Config: filterset.Config{
						MatchType: filterset.Strict,
					},
					Devices: []string{"device_a", "device_b"},
				},
				ExcludeFSTypes: FSTypeMatchConfig{
					Config: filterset.Config{
						MatchType: filterset.Strict,
					},
					FSTypes: []string{"fs_type_b"},
				},
			},
			usageFunc: func(context.Context, string) (*disk.UsageStat, error) {
				return &disk.UsageStat{
					Fstype: "fs_type_a",
				}, nil
			},
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) {
				return []disk.PartitionStat{
					{
						Device:     "device_a",
						Mountpoint: "mount_point_a",
						Fstype:     "fs_type_a",
					},
					{
						Device:     "device_b",
						Mountpoint: "mount_point_d",
						Fstype:     "fs_type_c",
					},
				}, errors.New("invalid partitions collection")
			},
			expectMetrics:            true,
			expectedDeviceDataPoints: 2,
			expectedDeviceAttributes: []map[string]pcommon.Value{
				{
					"device":     pcommon.NewValueStr("device_a"),
					"mountpoint": pcommon.NewValueStr("mount_point_a"),
					"type":       pcommon.NewValueStr("fs_type_a"),
					"mode":       pcommon.NewValueStr("unknown"),
				},
				{
					"device":     pcommon.NewValueStr("device_b"),
					"mountpoint": pcommon.NewValueStr("mount_point_d"),
					"type":       pcommon.NewValueStr("fs_type_c"),
					"mode":       pcommon.NewValueStr("unknown"),
				},
			},
			expectedErr:      "failed collecting partitions information: invalid partitions collection",
			failedMetricsLen: new(int),
			continueOnErr:    true,
		},
		{
			name:        "Usage Error",
			usageFunc:   func(context.Context, string) (*disk.UsageStat, error) { return nil, errors.New("err2") },
			expectedErr: "err2",
		},
		{
			name: "Do not report duplicate mount points",
			config: Config{
				MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
			},
			usageFunc: func(context.Context, string) (*disk.UsageStat, error) {
				return &disk.UsageStat{
					Fstype: "fs_type_a",
				}, nil
			},
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) {
				return []disk.PartitionStat{
					{
						Device:     "device_a",
						Mountpoint: "mount_point_a",
						Fstype:     "fs_type_a",
					},
					{
						Device:     "device_a",
						Mountpoint: "mount_point_a",
						Fstype:     "fs_type_a",
					},
				}, nil
			},
			expectMetrics:            true,
			expectedDeviceDataPoints: 1,
			expectedDeviceAttributes: []map[string]pcommon.Value{
				{
					"device":     pcommon.NewValueStr("device_a"),
					"mountpoint": pcommon.NewValueStr("mount_point_a"),
					"type":       pcommon.NewValueStr("fs_type_a"),
					"mode":       pcommon.NewValueStr("unknown"),
				},
			},
		},
		{
			name: "Skip empty partitions",
			partitionsFunc: func(context.Context, bool) ([]disk.PartitionStat, error) {
				return []disk.PartitionStat{{}, {}}, nil
			},
			usageFunc: func(context.Context, string) (*disk.UsageStat, error) {
				return nil, errors.New("usage should not be called for empty partitions")
			},
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			envMap := common.EnvMap{}
			maps.Copy(envMap, test.osEnv)
			ctx := context.WithValue(t.Context(), common.EnvKey, envMap)
			test.config.SetRootPath(test.rootPath)
			scraper, err := newFileSystemScraper(ctx, scrapertest.NewNopSettings(metadata.Type), &test.config)
			if test.newErrRegex != "" {
				require.Error(t, err)
				require.Regexp(t, test.newErrRegex, err)
				return
			}
			require.NoError(t, err, "Failed to create file system scraper: %v", err)

			if test.partitionsFunc != nil {
				scraper.partitions = test.partitionsFunc
			}
			if test.usageFunc != nil {
				scraper.usage = test.usageFunc
			}
			if test.bootTimeFunc != nil {
				scraper.bootTime = test.bootTimeFunc
			}

			err = scraper.start(ctx, componenttest.NewNopHost())
			if test.initializationErr != "" {
				assert.EqualError(t, err, test.initializationErr)
				return
			}
			require.NoError(t, err, "Failed to initialize file system scraper: %v", err)

			md, err := scraper.scrape(ctx)
			if test.expectedErr != "" {
				assert.ErrorContains(t, err, test.expectedErr)

				isPartial := scrapererror.IsPartialScrapeError(err)
				assert.True(t, isPartial)
				if isPartial {
					var scraperErr scrapererror.PartialScrapeError
					require.ErrorAs(t, err, &scraperErr)
					expectedFailedMetricsLen := metricsLen
					if test.failedMetricsLen != nil {
						expectedFailedMetricsLen = *test.failedMetricsLen
					}
					assert.Equal(t, expectedFailedMetricsLen, scraperErr.Failed)
				}
				if !test.continueOnErr {
					return
				}
			} else {
				require.NoError(t, err, "Failed to scrape metrics: %v", err)
			}

			if !test.expectMetrics {
				assert.Equal(t, 0, md.MetricCount())
				return
			}

			assert.GreaterOrEqual(t, md.MetricCount(), 1)

			metrics := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
			m, err := findMetricByName(metrics, "system.filesystem.usage")
			assert.NoError(t, err)
			assertFileSystemUsageMetricValid(
				t,
				m,
				test.expectedDeviceDataPoints*fileSystemStatesLen,
				test.expectedDeviceAttributes,
				fileSystemStatesLen,
			)

			if isUnix() {
				assertFileSystemUsageMetricHasUnixSpecificStateLabels(t, m)
				m, err = findMetricByName(metrics, "system.filesystem.inodes.usage")
				assert.NoError(t, err)
				inodeStatesLen := 2 // we have 2 states for inodes, free and used
				assertFileSystemUsageMetricValid(
					t,
					m,
					test.expectedDeviceDataPoints*2,
					test.expectedDeviceAttributes,
					inodeStatesLen,
				)
			}

			internal.AssertSameTimeStampForAllMetrics(t, metrics)
		})
	}
}

func findMetricByName(metrics pmetric.MetricSlice, name string) (pmetric.Metric, error) {
	for i := 0; i < metrics.Len(); i++ {
		if metrics.At(i).Name() == name {
			return metrics.At(i), nil
		}
	}
	return pmetric.Metric{}, fmt.Errorf("no metric found with name %s", name)
}

func assertFileSystemUsageMetricValid(
	t *testing.T,
	metric pmetric.Metric,
	expectedDeviceDataPoints int,
	expectedDeviceAttributes []map[string]pcommon.Value,
	minDataPoints int,
) {
	for i := 0; i < metric.Sum().DataPoints().Len(); i++ {
		for _, label := range []string{"device", "type", "mode", "mountpoint"} {
			internal.AssertSumMetricHasAttribute(t, metric, i, label)
		}
	}

	if expectedDeviceDataPoints > 0 {
		assert.Equal(t, expectedDeviceDataPoints, metric.Sum().DataPoints().Len())

		// Assert label values if specified.
		if expectedDeviceAttributes != nil {
			dpsPerDevice := expectedDeviceDataPoints / len(expectedDeviceAttributes)
			deviceIdx := 0
			for i := 0; i < metric.Sum().DataPoints().Len(); i += dpsPerDevice {
				for j := i; j < i+dpsPerDevice; j++ {
					for labelKey, labelValue := range expectedDeviceAttributes[deviceIdx] {
						internal.AssertSumMetricHasAttributeValue(t, metric, j, labelKey, labelValue)
					}
				}
				deviceIdx++
			}
		}
	} else {
		assert.GreaterOrEqual(t, metric.Sum().DataPoints().Len(), minDataPoints)
	}
	internal.AssertSumMetricHasAttributeValue(t, metric, 0, "state",
		pcommon.NewValueStr(metadata.AttributeStateUsed.String()))
	internal.AssertSumMetricHasAttributeValue(t, metric, 1, "state",
		pcommon.NewValueStr(metadata.AttributeStateFree.String()))
}

func assertFileSystemUsageMetricHasUnixSpecificStateLabels(t *testing.T, metric pmetric.Metric) {
	internal.AssertSumMetricHasAttributeValue(t, metric, 2, "state",
		pcommon.NewValueStr(metadata.AttributeStateReserved.String()))
}

func TestScrape_UtilizationExcludesReservedBlocks(t *testing.T) {
	cfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg.Metrics.SystemFilesystemUtilization.Enabled = true

	scraper, err := newFileSystemScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{
		MetricsBuilderConfig: cfg,
	})
	require.NoError(t, err)

	scraper.partitions = func(context.Context, bool) ([]disk.PartitionStat, error) {
		return []disk.PartitionStat{{Device: "/dev/sda1", Mountpoint: "/", Fstype: "ext4"}}, nil
	}
	scraper.usage = func(context.Context, string) (*disk.UsageStat, error) {
		return &disk.UsageStat{Total: 100, Used: 60, Free: 35}, nil
	}

	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))
	md, err := scraper.scrape(t.Context())
	require.NoError(t, err)

	metrics := md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics()
	m, err := findMetricByName(metrics, "system.filesystem.utilization")
	require.NoError(t, err)
	require.Equal(t, 1, m.Gauge().DataPoints().Len())

	actual := m.Gauge().DataPoints().At(0).DoubleValue()
	assert.Equal(t, 0.63, actual, "utilization should be Used/(Used+Free), not Used/Total")
}

func TestScrape_BlockedUsageDoesNotStallScrape(t *testing.T) {
	scraper, err := newFileSystemScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	})
	require.NoError(t, err)
	scraper.usageTimeout = 50 * time.Millisecond

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var stuckCalls atomic.Int32

	scraper.partitions = func(context.Context, bool) ([]disk.PartitionStat, error) {
		return []disk.PartitionStat{
			{Device: "/dev/sda1", Mountpoint: "/", Fstype: "ext4"},
			{Device: "nfs:/share", Mountpoint: "/mnt/stuck", Fstype: "nfs4"},
		}, nil
	}
	scraper.usage = func(_ context.Context, mountpoint string) (*disk.UsageStat, error) {
		// translateMountpoint uses filepath.Join, so the path has OS separators.
		if filepath.ToSlash(mountpoint) == "/mnt/stuck" {
			stuckCalls.Add(1)
			<-release // ignores ctx, like statfs in D state
		}
		return &disk.UsageStat{Total: 100, Used: 60, Free: 40}, nil
	}
	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))

	// Run the scrapes in a goroutine so a regression fails instead of hanging.
	type scrapeResult struct {
		md  pmetric.Metrics
		err error
	}
	done := make(chan scrapeResult, 1)
	go func() {
		var r scrapeResult
		for range 2 {
			r.md, r.err = scraper.scrape(t.Context())
		}
		done <- r
	}()

	select {
	case r := <-done:
		require.Error(t, r.err)
		assert.True(t, scrapererror.IsPartialScrapeError(r.err))
		assert.Contains(t, r.err.Error(), filepath.FromSlash("/mnt/stuck"))

		// The healthy mount is still reported.
		m, err := findMetricByName(r.md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics(), "system.filesystem.usage")
		require.NoError(t, err)
		for _, dp := range m.Sum().DataPoints().All() {
			mp, _ := dp.Attributes().Get("mountpoint")
			assert.Equal(t, "/", mp.Str())
		}
		assert.Positive(t, m.Sum().DataPoints().Len())
	case <-time.After(10 * time.Second):
		t.Fatal("scrape blocked on a hung usage call")
	}

	// The second scrape must not start another call for the stuck mount.
	assert.Equal(t, int32(1), stuckCalls.Load())
}

// With a receiver timeout, silent mounts listed first must not use up the
// shared deadline before the healthy mounts after them are read, and the
// scrape must wait for the deadline once, not once per silent mount.
func TestScrape_SilentMountsDoNotStarveHealthyOnes(t *testing.T) {
	scraper, err := newFileSystemScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	})
	require.NoError(t, err)

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	scraper.partitions = func(context.Context, bool) ([]disk.PartitionStat, error) {
		return []disk.PartitionStat{
			{Device: "nfs:/a", Mountpoint: "/mnt/stuck-a", Fstype: "nfs4"},
			{Device: "nfs:/b", Mountpoint: "/mnt/stuck-b", Fstype: "nfs4"},
			{Device: "/dev/sda1", Mountpoint: "/", Fstype: "ext4"},
			{Device: "/dev/sdb1", Mountpoint: "/data", Fstype: "ext4"},
		}, nil
	}
	scraper.usage = func(_ context.Context, mountpoint string) (*disk.UsageStat, error) {
		if strings.HasPrefix(filepath.ToSlash(mountpoint), "/mnt/stuck") {
			<-release // ignores ctx, like statfs in D state
		}
		return &disk.UsageStat{Total: 100, Used: 60, Free: 40}, nil
	}
	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))

	const deadline = 300 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	defer cancel()

	start := time.Now()
	md, err := scraper.scrape(ctx)
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Contains(t, err.Error(), filepath.FromSlash("/mnt/stuck-a"))
	assert.Contains(t, err.Error(), filepath.FromSlash("/mnt/stuck-b"))
	assert.NotContains(t, err.Error(), filepath.FromSlash("/data"))
	assert.Less(t, elapsed, 2*deadline, "silent mounts were waited on one after another")

	m, err := findMetricByName(md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics(), "system.filesystem.usage")
	require.NoError(t, err)
	reported := map[string]bool{}
	for _, dp := range m.Sum().DataPoints().All() {
		mp, _ := dp.Attributes().Get("mountpoint")
		reported[mp.Str()] = true
	}
	assert.Equal(t, map[string]bool{"/": true, "/data": true}, reported)
}

// Two mount-table entries can share a mountpoint, e.g. an autofs placeholder
// and the filesystem mounted over it. Both must be reported, and the shared
// path must not race itself in usageInFlight.
func TestScrape_SharedMountpointReportsBothEntries(t *testing.T) {
	scraper, err := newFileSystemScraper(t.Context(), scrapertest.NewNopSettings(metadata.Type), &Config{
		MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig(),
	})
	require.NoError(t, err)

	scraper.partitions = func(context.Context, bool) ([]disk.PartitionStat, error) {
		return []disk.PartitionStat{
			{Device: "systemd-1", Mountpoint: "/mnt/auto", Fstype: "autofs"},
			{Device: "nfs:/export", Mountpoint: "/mnt/auto", Fstype: "nfs4"},
		}, nil
	}
	var calls atomic.Int32
	scraper.usage = func(context.Context, string) (*disk.UsageStat, error) {
		calls.Add(1)
		// Slow enough that concurrent calls for the same path would overlap.
		time.Sleep(100 * time.Millisecond)
		return &disk.UsageStat{Total: 100, Used: 60, Free: 40}, nil
	}
	require.NoError(t, scraper.start(t.Context(), componenttest.NewNopHost()))

	md, err := scraper.scrape(t.Context())
	require.NoError(t, err)
	assert.Equal(t, int32(1), calls.Load())

	m, err := findMetricByName(md.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics(), "system.filesystem.usage")
	require.NoError(t, err)
	devices := map[string]bool{}
	for _, dp := range m.Sum().DataPoints().All() {
		d, _ := dp.Attributes().Get("device")
		devices[d.Str()] = true
	}
	assert.Equal(t, map[string]bool{"systemd-1": true, "nfs:/export": true}, devices)
}

func TestTranslateMountpoint(t *testing.T) {
	tests := []struct {
		name       string
		rootPath   string
		mountpoint string
		env        common.EnvMap
		expected   string
	}{
		{
			name:       "empty rootPath",
			rootPath:   "",
			mountpoint: "/data",
			expected:   "/data",
		},
		{
			name:       "rootPath is filesystem root",
			rootPath:   "/",
			mountpoint: "/data",
			expected:   "/data",
		},
		{
			name:       "rootPath prepended to mountpoint",
			rootPath:   "/hostfs",
			mountpoint: "/data",
			expected:   "/hostfs/data",
		},
		{
			name:       "mountpoint already has rootPath prefix",
			rootPath:   "/hostfs",
			mountpoint: "/hostfs/data",
			expected:   "/hostfs/data",
		},
		{
			name:       "mountpoint already has rootPath prefix, rootPath has trailing slash",
			rootPath:   "/hostfs/",
			mountpoint: "/hostfs/data",
			expected:   "/hostfs/data",
		},
		{
			name:       "mountpoint equals rootPath",
			rootPath:   "/hostfs",
			mountpoint: "/hostfs",
			expected:   "/hostfs",
		},
		{
			name:       "mountpoint has rootPath as partial prefix",
			rootPath:   "/host",
			mountpoint: "/hostdata",
			expected:   "/host/hostdata",
		},
		{
			name:       "HOST_PROC_MOUNTINFO set skips translation",
			rootPath:   "/hostfs",
			mountpoint: "/data",
			env: common.EnvMap{
				common.HostProcMountinfo: "/proc/1/mountinfo",
			},
			expected: "/data",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := make(common.EnvMap, len(tt.env))
			for k, v := range tt.env {
				env[k] = filepath.FromSlash(v)
			}
			ctx := context.WithValue(t.Context(), common.EnvKey, env)

			// translateMountpoint() runs conditionally filepath.Join(), which runs filepath.Clean(),
			// which replaces / with the platform-specific path separator.
			// Therefore, use filepath.FromSlash() here to account for differences in path separator between platforms.
			result := translateMountpoint(ctx, filepath.FromSlash(tt.rootPath), filepath.FromSlash(tt.mountpoint))
			assert.Equal(t, filepath.FromSlash(tt.expected), result)
		})
	}
}

func isUnix() bool {
	return slices.Contains([]string{"linux", "darwin", "freebsd", "openbsd", "solaris"}, runtime.GOOS)
}
