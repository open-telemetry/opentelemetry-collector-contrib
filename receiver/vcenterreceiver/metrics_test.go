// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package vcenterreceiver // import github.com/open-telemetry/opentelemetry-collector-contrib/receiver/vcenterreceiver

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/vcenterreceiver/internal/metadata"
)

func TestRecordVMStats_IncompleteDataDoesNotPanic(t *testing.T) {
	scraper := &vcenterMetricScraper{
		mb: metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
	}
	ts := pcommon.NewTimestampFromTime(time.Now())

	validVM := &mo.VirtualMachine{
		Config: &types.VirtualMachineConfigInfo{},
		Summary: types.VirtualMachineSummary{
			Storage: &types.VirtualMachineStorageSummary{},
		},
	}
	validHost := &mo.HostSystem{
		Summary: types.HostListSummary{
			Hardware: &types.HostHardwareSummary{},
		},
	}

	testCases := []struct {
		name string
		vm   *mo.VirtualMachine
		hs   *mo.HostSystem
	}{
		{
			name: "nil vm config",
			vm: &mo.VirtualMachine{
				Summary: types.VirtualMachineSummary{
					Storage: &types.VirtualMachineStorageSummary{},
				},
			},
			hs: validHost,
		},
		{
			name: "nil vm storage summary",
			vm: &mo.VirtualMachine{
				Config: &types.VirtualMachineConfigInfo{},
			},
			hs: validHost,
		},
		{
			name: "nil host",
			vm:   validVM,
			hs:   nil,
		},
		{
			name: "nil host summary hardware",
			vm:   validVM,
			hs:   &mo.HostSystem{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.NotPanics(t, func() {
				scraper.recordVMStats(ts, tc.vm, tc.hs)
			})
		})
	}
}

func TestBuildVMMetrics_IncompleteVMSkipsWithoutError(t *testing.T) {
	scraper := &vcenterMetricScraper{
		scrapeData: &vcenterScrapeData{
			computesByRef: map[string]*mo.ComputeResource{
				"cr-1": {},
			},
		},
	}

	vm := &mo.VirtualMachine{
		Runtime: types.VirtualMachineRuntimeInfo{PowerState: types.VirtualMachinePowerStatePoweredOff},
	}
	vmRefToComputeRef := map[string]*types.ManagedObjectReference{
		"": {Type: "ComputeResource", Value: "cr-1"},
	}

	crRef, groupInfo, err := scraper.buildVMMetrics(
		pcommon.NewTimestampFromTime(time.Now()),
		&mo.Datacenter{},
		vm,
		vmRefToComputeRef,
	)

	require.NoError(t, err)
	require.NotNil(t, crRef)
	require.NotNil(t, groupInfo)
	require.Equal(t, int64(1), groupInfo.poweredOff)
	require.Equal(t, int64(0), groupInfo.poweredOn)
	require.Equal(t, int64(0), groupInfo.templates)
}

func TestRecordHostSystemStats_NoHardwareSummary(t *testing.T) {
	scraper := newStateMetricsScraper()
	host := &mo.HostSystem{
		Summary: types.HostListSummary{
			QuickStats: types.HostListSummaryQuickStats{
				OverallCpuUsage:    140,
				OverallMemoryUsage: 1404,
			},
		},
	}

	require.NotPanics(t, func() {
		scraper.recordHostSystemStats(pcommon.NewTimestampFromTime(time.Now()), host)
	})

	metrics := scraper.mb.Emit()
	require.Equal(t, map[string]float64{"": 140}, metricDataPoints(metrics, "vcenter.host.cpu.usage"))
	require.Equal(t, map[string]float64{"": 1404}, metricDataPoints(metrics, "vcenter.host.memory.usage"))
	require.Empty(t, metricDataPoints(metrics, "vcenter.host.cpu.capacity"))
	require.Empty(t, metricDataPoints(metrics, "vcenter.host.cpu.utilization"))
	require.Empty(t, metricDataPoints(metrics, "vcenter.host.memory.utilization"))
}

func TestProcessHosts_NoHardwareSummary(t *testing.T) {
	crRef := types.ManagedObjectReference{Type: "ClusterComputeResource", Value: "domain-c1"}
	newHost := func(name string, hardware *types.HostHardwareSummary) *mo.HostSystem {
		host := &mo.HostSystem{
			Summary: types.HostListSummary{Hardware: hardware},
			Vm:      []types.ManagedObjectReference{{Type: "VirtualMachine", Value: "vm-" + name}},
		}
		host.Self = types.ManagedObjectReference{Type: "HostSystem", Value: name}
		host.Name = name
		host.Parent = &crRef
		return host
	}

	scraper := newIncompleteDataScraper()
	scraper.scrapeData.computesByRef[crRef.Value] = &mo.ComputeResource{}
	scraper.scrapeData.hostsByRef["host-1"] = newHost("host-1", &types.HostHardwareSummary{MemorySize: 1 << 30, NumCpuCores: 2, CpuMhz: 1000})
	scraper.scrapeData.hostsByRef["host-2"] = newHost("host-2", nil)

	dcStats := &datacenterStats{HostStats: map[string]map[types.ManagedEntityStatus]int64{}}
	errs := &scrapererror.ScrapeErrors{}
	var vmRefToComputeRef map[string]*types.ManagedObjectReference
	require.NotPanics(t, func() {
		vmRefToComputeRef = scraper.processHosts(pcommon.NewTimestampFromTime(time.Now()), &mo.Datacenter{}, dcStats, errs)
	})

	err := errs.Combine()
	require.ErrorContains(t, err, "no hardware summary found for Host: host-2")
	require.True(t, scrapererror.IsPartialScrapeError(err))
	// Only the host with a hardware summary counts towards the Datacenter limits
	require.Equal(t, int64(2000), dcStats.CPULimit)
	require.Equal(t, int64(1<<30), dcStats.MemoryLimit)
	// The VMs of both hosts are still mapped to their ComputeResource
	require.Equal(t, map[string]*types.ManagedObjectReference{"vm-host-1": &crRef, "vm-host-2": &crRef}, vmRefToComputeRef)
}

func TestProcessClusters_IncompleteData(t *testing.T) {
	testCases := []struct {
		name             string
		cluster          *mo.ComputeResource
		wantErr          string
		wantClusterCount int64
	}{
		{
			name:    "no summary",
			cluster: &mo.ComputeResource{},
			wantErr: "no summary found for Cluster: cluster-1",
		},
		{
			name: "no configurationEx",
			cluster: &mo.ComputeResource{
				Summary: &types.ClusterComputeResourceSummary{
					ComputeResourceSummary: types.ComputeResourceSummary{OverallStatus: types.ManagedEntityStatusGreen},
				},
			},
			wantClusterCount: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.cluster.Self = types.ManagedObjectReference{Type: "ClusterComputeResource", Value: "domain-c1"}
			tc.cluster.Name = "cluster-1"

			scraper := newIncompleteDataScraper()
			scraper.scrapeData.computesByRef["domain-c1"] = tc.cluster

			dcStats := &datacenterStats{ClusterStatusCounts: map[types.ManagedEntityStatus]int64{}}
			errs := &scrapererror.ScrapeErrors{}
			require.NotPanics(t, func() {
				scraper.processClusters(
					pcommon.NewTimestampFromTime(time.Now()),
					&mo.Datacenter{},
					map[string]*vmGroupInfo{"domain-c1": {}},
					dcStats,
					errs,
				)
			})

			err := errs.Combine()
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.True(t, scrapererror.IsPartialScrapeError(err))
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.wantClusterCount, dcStats.ClusterStatusCounts[types.ManagedEntityStatusGreen])
			require.Len(t, metricDataPoints(scraper.mb.Emit(), "vcenter.cluster.cpu.limit"), int(tc.wantClusterCount))
		})
	}
}

func TestBuildResourcePoolMetrics_NoSummary(t *testing.T) {
	scraper := newIncompleteDataScraper()
	scraper.scrapeData.computesByRef["domain-c1"] = &mo.ComputeResource{}

	rp := &mo.ResourcePool{Owner: types.ManagedObjectReference{Type: "ClusterComputeResource", Value: "domain-c1"}}
	rp.Self = types.ManagedObjectReference{Type: "ResourcePool", Value: "resgroup-1"}
	rp.Name = "pool-1"
	iPath := "/dc/host/cluster-1/Resources/pool-1"
	scraper.scrapeData.rPoolIPathsByRef["resgroup-1"] = &iPath

	var err error
	require.NotPanics(t, func() {
		err = scraper.buildResourcePoolMetrics(pcommon.NewTimestampFromTime(time.Now()), &mo.Datacenter{}, rp)
	})
	require.ErrorContains(t, err, "no summary found for ResourcePool: pool-1")
}

func TestRecordResourcePoolStats_NoShares(t *testing.T) {
	scraper := newIncompleteDataScraper()
	rp := &mo.ResourcePool{Summary: &types.ResourcePoolSummary{}}

	require.NotPanics(t, func() {
		scraper.recordResourcePoolStats(pcommon.NewTimestampFromTime(time.Now()), rp)
	})

	metrics := scraper.mb.Emit()
	require.Empty(t, metricDataPoints(metrics, "vcenter.resource_pool.cpu.shares"))
	require.Empty(t, metricDataPoints(metrics, "vcenter.resource_pool.memory.shares"))
}

// newIncompleteDataScraper returns a scraper with the default metrics enabled and no scraped data.
func newIncompleteDataScraper() *vcenterMetricScraper {
	cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
	return &vcenterMetricScraper{
		config:     cfg,
		logger:     zap.NewNop(),
		mb:         metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, receivertest.NewNopSettings(metadata.Type)),
		scrapeData: newVcenterScrapeData(),
	}
}

func TestRecordVMStats_CPUMetricsFollowPowerStateNotUsage(t *testing.T) {
	// An idle VM reports 0 MHz of CPU usage. That is a valid measurement, not a
	// sign that the VM is unavailable, so it must not suppress the CPU metrics.
	// Availability is decided by the power state instead.
	testCases := []struct {
		name        string
		powerState  types.VirtualMachinePowerState
		cpuUsage    int32
		wantMetrics map[string]float64
	}{
		{
			name:       "idle powered on vm still reports cpu metrics",
			powerState: types.VirtualMachinePowerStatePoweredOn,
			cpuUsage:   0,
			wantMetrics: map[string]float64{
				"vcenter.vm.cpu.usage":       0,
				"vcenter.vm.cpu.utilization": 0,
				"vcenter.vm.cpu.readiness":   3,
			},
		},
		{
			name:       "busy powered on vm reports cpu metrics",
			powerState: types.VirtualMachinePowerStatePoweredOn,
			cpuUsage:   500,
			wantMetrics: map[string]float64{
				"vcenter.vm.cpu.usage":       500,
				"vcenter.vm.cpu.utilization": 25,
				"vcenter.vm.cpu.readiness":   3,
			},
		},
		{
			name:        "powered off vm reports no cpu metrics",
			powerState:  types.VirtualMachinePowerStatePoweredOff,
			cpuUsage:    0,
			wantMetrics: map[string]float64{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scraper := &vcenterMetricScraper{
				mb: metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
			}
			vm := &mo.VirtualMachine{
				Config: &types.VirtualMachineConfigInfo{
					Hardware: types.VirtualHardware{NumCPU: 2},
				},
				Runtime: types.VirtualMachineRuntimeInfo{PowerState: tc.powerState},
				Summary: types.VirtualMachineSummary{
					Storage: &types.VirtualMachineStorageSummary{},
					QuickStats: types.VirtualMachineQuickStats{
						OverallCpuUsage:     tc.cpuUsage,
						OverallCpuReadiness: 3,
					},
				},
			}
			host := &mo.HostSystem{
				Summary: types.HostListSummary{
					Hardware: &types.HostHardwareSummary{CpuMhz: 1000},
				},
			}

			scraper.recordVMStats(pcommon.NewTimestampFromTime(time.Now()), vm, host)

			got := cpuMetricValues(scraper.mb.Emit())
			require.Equal(t, tc.wantMetrics, got)
		})
	}
}

// cpuMetricValues returns the first data point of every vcenter.vm.cpu.* metric,
// keyed by metric name.
func cpuMetricValues(metrics pmetric.Metrics) map[string]float64 {
	values := map[string]float64{}
	rms := metrics.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				m := ms.At(k)
				if !strings.HasPrefix(m.Name(), "vcenter.vm.cpu.") {
					continue
				}
				var dps pmetric.NumberDataPointSlice
				switch m.Type() {
				case pmetric.MetricTypeGauge:
					dps = m.Gauge().DataPoints()
				case pmetric.MetricTypeSum:
					dps = m.Sum().DataPoints()
				default:
					continue
				}
				if dps.Len() == 0 {
					continue
				}
				dp := dps.At(0)
				if dp.ValueType() == pmetric.NumberDataPointValueTypeInt {
					values[m.Name()] = float64(dp.IntValue())
				} else {
					values[m.Name()] = dp.DoubleValue()
				}
			}
		}
	}
	return values
}

var (
	hostPowerStates            = []string{"on", "off", "standby", "unknown"}
	hostConnectionStates       = []string{"connected", "disconnected", "not_responding", "unknown"}
	datastoreMaintenanceStates = []string{"normal", "entering_maintenance", "in_maintenance", "unknown"}
	vmPowerStates              = []string{"on", "off", "suspended", "unknown"}
)

func TestRecordHostSystemStats_StateMetrics(t *testing.T) {
	testCases := []struct {
		name                string
		powerState          types.HostSystemPowerState
		connectionState     types.HostSystemConnectionState
		wantPowerState      map[string]float64
		wantConnectionState map[string]float64
	}{
		{
			name:                "powered on and connected host",
			powerState:          types.HostSystemPowerStatePoweredOn,
			connectionState:     types.HostSystemConnectionStateConnected,
			wantPowerState:      stateValues("power_state", "on", hostPowerStates),
			wantConnectionState: stateValues("vcenter.host.connection.state", "connected", hostConnectionStates),
		},
		{
			name:                "powered off and not responding host",
			powerState:          types.HostSystemPowerStatePoweredOff,
			connectionState:     types.HostSystemConnectionStateNotResponding,
			wantPowerState:      stateValues("power_state", "off", hostPowerStates),
			wantConnectionState: stateValues("vcenter.host.connection.state", "not_responding", hostConnectionStates),
		},
		{
			name:                "host in standby",
			powerState:          types.HostSystemPowerStateStandBy,
			connectionState:     types.HostSystemConnectionStateConnected,
			wantPowerState:      stateValues("power_state", "standby", hostPowerStates),
			wantConnectionState: stateValues("vcenter.host.connection.state", "connected", hostConnectionStates),
		},
		{
			name:                "unrecognized states are reported as unknown",
			powerState:          "someNewState",
			connectionState:     "someNewState",
			wantPowerState:      stateValues("power_state", "unknown", hostPowerStates),
			wantConnectionState: stateValues("vcenter.host.connection.state", "unknown", hostConnectionStates),
		},
		{
			name:                "missing states are not reported",
			powerState:          "",
			connectionState:     "",
			wantPowerState:      map[string]float64{},
			wantConnectionState: map[string]float64{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scraper := newStateMetricsScraper()
			host := newTestHost()
			host.Runtime.PowerState = tc.powerState
			host.Runtime.ConnectionState = tc.connectionState

			scraper.recordHostSystemStats(pcommon.NewTimestampFromTime(time.Now()), host)

			metrics := scraper.mb.Emit()
			require.Equal(t, tc.wantPowerState, metricDataPoints(metrics, "vcenter.host.power.status"))
			require.Equal(t, tc.wantConnectionState, metricDataPoints(metrics, "vcenter.host.connection.status"))
		})
	}
}

func TestRecordDatacenterStats_HostPowerState(t *testing.T) {
	scraper := &vcenterMetricScraper{
		mb: metadata.NewMetricsBuilder(metadata.NewDefaultMetricsBuilderConfig(), receivertest.NewNopSettings(metadata.Type)),
	}
	dcStats := &datacenterStats{
		HostStats: map[string]map[types.ManagedEntityStatus]int64{
			string(types.HostSystemPowerStatePoweredOn): {types.ManagedEntityStatusGreen: 2},
			string(types.HostSystemPowerStateStandBy):   {types.ManagedEntityStatusGreen: 1},
		},
	}

	scraper.recordDatacenterStats(pcommon.NewTimestampFromTime(time.Now()), dcStats)

	require.Equal(t,
		map[string]float64{
			"status=green,power_state=on":      2,
			"status=green,power_state=standby": 1,
		},
		metricDataPoints(scraper.mb.Emit(), "vcenter.datacenter.host.count"),
	)
}

func TestRecordHostSystemStats_Uptime(t *testing.T) {
	testCases := []struct {
		name       string
		powerState types.HostSystemPowerState
		uptime     int32
		wantUptime map[string]float64
	}{
		{
			name:       "powered on host reports the uptime from the host",
			powerState: types.HostSystemPowerStatePoweredOn,
			uptime:     3456000,
			wantUptime: map[string]float64{"": 3456000},
		},
		{
			name:       "powered off host reports no uptime",
			powerState: types.HostSystemPowerStatePoweredOff,
			uptime:     3456000,
			wantUptime: map[string]float64{},
		},
		{
			name:       "host without uptime reports no uptime",
			powerState: types.HostSystemPowerStatePoweredOn,
			uptime:     0,
			wantUptime: map[string]float64{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scraper := newStateMetricsScraper()
			host := newTestHost()
			host.Runtime.PowerState = tc.powerState
			host.Summary.QuickStats.Uptime = tc.uptime

			scraper.recordHostSystemStats(pcommon.NewTimestampFromTime(time.Now()), host)

			require.Equal(t, tc.wantUptime, metricDataPoints(scraper.mb.Emit(), "vcenter.host.uptime"))
		})
	}
}

func TestRecordHostSystemStats_AlarmCount(t *testing.T) {
	scraper := newStateMetricsScraper()
	host := newTestHost()
	host.TriggeredAlarmState = []types.AlarmState{
		{OverallStatus: types.ManagedEntityStatusRed},
		{OverallStatus: types.ManagedEntityStatusRed},
		{OverallStatus: types.ManagedEntityStatusYellow},
	}

	scraper.recordHostSystemStats(pcommon.NewTimestampFromTime(time.Now()), host)

	require.Equal(t,
		map[string]float64{"vcenter.alarm.state=red": 2, "vcenter.alarm.state=yellow": 1},
		metricDataPoints(scraper.mb.Emit(), "vcenter.host.alarm.count"),
	)
}

func TestCountTriggeredAlarmsByStatus(t *testing.T) {
	testCases := []struct {
		name       string
		alarms     []types.AlarmState
		wantRed    int64
		wantYellow int64
	}{
		{
			name:       "no triggered alarms",
			alarms:     nil,
			wantRed:    0,
			wantYellow: 0,
		},
		{
			name: "only red and yellow alarms are counted",
			alarms: []types.AlarmState{
				{OverallStatus: types.ManagedEntityStatusRed},
				{OverallStatus: types.ManagedEntityStatusYellow},
				{OverallStatus: types.ManagedEntityStatusRed},
				{OverallStatus: types.ManagedEntityStatusGreen},
				{OverallStatus: types.ManagedEntityStatusGray},
			},
			wantRed:    2,
			wantYellow: 1,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			red, yellow := countTriggeredAlarmsByStatus(tc.alarms)
			require.Equal(t, tc.wantRed, red)
			require.Equal(t, tc.wantYellow, yellow)
		})
	}
}

func TestRecordDatastoreStats_StateMetrics(t *testing.T) {
	noAlarms := map[string]float64{"vcenter.alarm.state=red": 0, "vcenter.alarm.state=yellow": 0}

	testCases := []struct {
		name                 string
		maintenanceMode      string
		alarms               []types.AlarmState
		wantMaintenanceState map[string]float64
		wantAlarmCount       map[string]float64
	}{
		{
			name:                 "datastore in normal mode with a red alarm",
			maintenanceMode:      string(types.DatastoreSummaryMaintenanceModeStateNormal),
			alarms:               []types.AlarmState{{OverallStatus: types.ManagedEntityStatusRed}},
			wantMaintenanceState: stateValues("vcenter.datastore.maintenance.state", "normal", datastoreMaintenanceStates),
			wantAlarmCount:       map[string]float64{"vcenter.alarm.state=red": 1, "vcenter.alarm.state=yellow": 0},
		},
		{
			name:                 "datastore entering maintenance",
			maintenanceMode:      string(types.DatastoreSummaryMaintenanceModeStateEnteringMaintenance),
			wantMaintenanceState: stateValues("vcenter.datastore.maintenance.state", "entering_maintenance", datastoreMaintenanceStates),
			wantAlarmCount:       noAlarms,
		},
		{
			name:                 "datastore in maintenance",
			maintenanceMode:      string(types.DatastoreSummaryMaintenanceModeStateInMaintenance),
			wantMaintenanceState: stateValues("vcenter.datastore.maintenance.state", "in_maintenance", datastoreMaintenanceStates),
			wantAlarmCount:       noAlarms,
		},
		{
			name:                 "unrecognized maintenance mode is reported as unknown",
			maintenanceMode:      "someNewMode",
			wantMaintenanceState: stateValues("vcenter.datastore.maintenance.state", "unknown", datastoreMaintenanceStates),
			wantAlarmCount:       noAlarms,
		},
		{
			name:                 "missing maintenance mode is not reported",
			maintenanceMode:      "",
			wantMaintenanceState: map[string]float64{},
			wantAlarmCount:       noAlarms,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scraper := newStateMetricsScraper()
			ds := &mo.Datastore{
				Summary: types.DatastoreSummary{
					Capacity:        100,
					FreeSpace:       40,
					MaintenanceMode: tc.maintenanceMode,
				},
			}
			ds.TriggeredAlarmState = tc.alarms

			scraper.recordDatastoreStats(pcommon.NewTimestampFromTime(time.Now()), ds)

			metrics := scraper.mb.Emit()
			require.Equal(t, tc.wantMaintenanceState, metricDataPoints(metrics, "vcenter.datastore.maintenance.status"))
			require.Equal(t, tc.wantAlarmCount, metricDataPoints(metrics, "vcenter.datastore.alarm.count"))
		})
	}
}

func TestRecordVMStats_PowerState(t *testing.T) {
	validHost := &mo.HostSystem{
		Summary: types.HostListSummary{
			Hardware: &types.HostHardwareSummary{CpuMhz: 1000},
		},
	}

	testCases := []struct {
		name           string
		powerState     types.VirtualMachinePowerState
		template       bool
		host           *mo.HostSystem
		wantPowerState map[string]float64
	}{
		{
			name:           "powered on vm",
			powerState:     types.VirtualMachinePowerStatePoweredOn,
			host:           validHost,
			wantPowerState: stateValues("power_state", "on", vmPowerStates),
		},
		{
			name:           "powered off vm",
			powerState:     types.VirtualMachinePowerStatePoweredOff,
			host:           validHost,
			wantPowerState: stateValues("power_state", "off", vmPowerStates),
		},
		{
			name:           "suspended vm",
			powerState:     types.VirtualMachinePowerStateSuspended,
			host:           validHost,
			wantPowerState: stateValues("power_state", "suspended", vmPowerStates),
		},
		{
			name:           "unrecognized power state is reported as unknown",
			powerState:     "someNewState",
			host:           validHost,
			wantPowerState: stateValues("power_state", "unknown", vmPowerStates),
		},
		{
			name:           "missing power state is not reported",
			powerState:     "",
			host:           validHost,
			wantPowerState: map[string]float64{},
		},
		{
			name:           "template reports no power state",
			powerState:     types.VirtualMachinePowerStatePoweredOff,
			template:       true,
			host:           validHost,
			wantPowerState: map[string]float64{},
		},
		{
			name:           "power state is reported even without host hardware",
			powerState:     types.VirtualMachinePowerStatePoweredOn,
			host:           &mo.HostSystem{},
			wantPowerState: stateValues("power_state", "on", vmPowerStates),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			scraper := newStateMetricsScraper()
			vm := &mo.VirtualMachine{
				Config:  &types.VirtualMachineConfigInfo{Template: tc.template},
				Runtime: types.VirtualMachineRuntimeInfo{PowerState: tc.powerState},
				Summary: types.VirtualMachineSummary{
					Storage: &types.VirtualMachineStorageSummary{},
				},
			}

			scraper.recordVMStats(pcommon.NewTimestampFromTime(time.Now()), vm, tc.host)

			require.Equal(t, tc.wantPowerState, metricDataPoints(scraper.mb.Emit(), "vcenter.vm.power.status"))
		})
	}
}

// newStateMetricsScraper returns a scraper with all host, datastore and VM state metrics enabled.
func newStateMetricsScraper() *vcenterMetricScraper {
	cfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg.Metrics.VcenterHostPowerStatus.Enabled = true
	cfg.Metrics.VcenterHostConnectionStatus.Enabled = true
	cfg.Metrics.VcenterHostUptime.Enabled = true
	cfg.Metrics.VcenterHostAlarmCount.Enabled = true
	cfg.Metrics.VcenterDatastoreMaintenanceStatus.Enabled = true
	cfg.Metrics.VcenterDatastoreAlarmCount.Enabled = true
	cfg.Metrics.VcenterVMPowerStatus.Enabled = true
	return &vcenterMetricScraper{
		mb: metadata.NewMetricsBuilder(cfg, receivertest.NewNopSettings(metadata.Type)),
	}
}

// newTestHost returns a host with the hardware summary that recordHostSystemStats requires.
func newTestHost() *mo.HostSystem {
	return &mo.HostSystem{
		Summary: types.HostListSummary{
			Hardware: &types.HostHardwareSummary{
				MemorySize:  1 << 30,
				NumCpuCores: 2,
				CpuMhz:      1000,
			},
		},
	}
}

// stateValues returns the expected data points of a state metric: 1 for the current state and 0 for every other state.
func stateValues(attribute, current string, states []string) map[string]float64 {
	values := map[string]float64{}
	for _, state := range states {
		values[attribute+"="+state] = 0
	}
	values[attribute+"="+current] = 1
	return values
}

// metricDataPoints returns the value of every data point of the named metric,
// keyed by the data point's attributes formatted as "key=value".
func metricDataPoints(metrics pmetric.Metrics, name string) map[string]float64 {
	values := map[string]float64{}
	rms := metrics.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				m := ms.At(k)
				if m.Name() != name {
					continue
				}
				var dps pmetric.NumberDataPointSlice
				switch m.Type() {
				case pmetric.MetricTypeGauge:
					dps = m.Gauge().DataPoints()
				case pmetric.MetricTypeSum:
					dps = m.Sum().DataPoints()
				default:
					continue
				}
				for l := 0; l < dps.Len(); l++ {
					dp := dps.At(l)
					var attrs []string
					dp.Attributes().Range(func(key string, value pcommon.Value) bool {
						attrs = append(attrs, key+"="+value.AsString())
						return true
					})
					if dp.ValueType() == pmetric.NumberDataPointValueTypeInt {
						values[strings.Join(attrs, ",")] = float64(dp.IntValue())
					} else {
						values[strings.Join(attrs, ",")] = dp.DoubleValue()
					}
				}
			}
		}
	}
	return values
}

func TestRecordClusterHAFailoverCapacity(t *testing.T) {
	enabled := true
	disabled := false
	percentagePolicy := &types.ClusterFailoverResourcesAdmissionControlPolicy{
		CpuFailoverResourcesPercent:    33,
		MemoryFailoverResourcesPercent: 25,
	}
	percentageInfo := &types.ClusterFailoverResourcesAdmissionControlInfo{
		CurrentCpuFailoverResourcesPercent:    92,
		CurrentMemoryFailoverResourcesPercent: 91,
	}
	newCluster := func(haEnabled, acEnabled *bool, policy types.BaseClusterDasAdmissionControlPolicy, info types.BaseClusterDasAdmissionControlInfo) *mo.ComputeResource {
		return &mo.ComputeResource{
			Summary: &types.ClusterComputeResourceSummary{
				AdmissionControlInfo: info,
			},
			ConfigurationEx: &types.ClusterConfigInfoEx{
				DasConfig: types.ClusterDasConfigInfo{
					Enabled:                 haEnabled,
					AdmissionControlEnabled: acEnabled,
					AdmissionControlPolicy:  policy,
				},
			},
		}
	}

	noData := map[string]float64{}

	testCases := []struct {
		name         string
		cr           *mo.ComputeResource
		wantCurrent  map[string]float64
		wantReserved map[string]float64
	}{
		{
			name:         "percentage policy",
			cr:           newCluster(&enabled, &enabled, percentagePolicy, percentageInfo),
			wantCurrent:  map[string]float64{"vcenter.resource.type=cpu": 92, "vcenter.resource.type=memory": 91},
			wantReserved: map[string]float64{"vcenter.resource.type=cpu": 33, "vcenter.resource.type=memory": 25},
		},
		{
			name:         "HA disabled",
			cr:           newCluster(&disabled, &enabled, percentagePolicy, percentageInfo),
			wantCurrent:  noData,
			wantReserved: noData,
		},
		{
			name:         "HA enabled unset",
			cr:           newCluster(nil, &enabled, percentagePolicy, percentageInfo),
			wantCurrent:  noData,
			wantReserved: noData,
		},
		{
			name:         "admission control disabled",
			cr:           newCluster(&enabled, &disabled, percentagePolicy, percentageInfo),
			wantCurrent:  noData,
			wantReserved: noData,
		},
		{
			name: "slot policy",
			cr: newCluster(&enabled, &enabled,
				&types.ClusterFailoverLevelAdmissionControlPolicy{FailoverLevel: 1},
				&types.ClusterFailoverLevelAdmissionControlInfo{CurrentFailoverLevel: 1}),
			wantCurrent:  noData,
			wantReserved: noData,
		},
		{
			name:         "missing admission control info",
			cr:           newCluster(&enabled, &enabled, percentagePolicy, nil),
			wantCurrent:  noData,
			wantReserved: noData,
		},
		{
			name: "standalone host compute resource",
			cr: &mo.ComputeResource{
				Summary:         &types.ComputeResourceSummary{},
				ConfigurationEx: &types.ComputeResourceConfigInfo{},
			},
			wantCurrent:  noData,
			wantReserved: noData,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mbc := metadata.NewDefaultMetricsBuilderConfig()
			mbc.Metrics.VcenterClusterHaFailoverCapacityCurrent.Enabled = true
			mbc.Metrics.VcenterClusterHaFailoverCapacityReserved.Enabled = true
			scraper := &vcenterMetricScraper{
				mb: metadata.NewMetricsBuilder(mbc, receivertest.NewNopSettings(metadata.Type)),
			}

			scraper.recordClusterHAFailoverCapacity(pcommon.NewTimestampFromTime(time.Now()), tc.cr)

			metrics := scraper.mb.Emit()
			require.Equal(t, tc.wantCurrent, metricDataPoints(metrics, "vcenter.cluster.ha.failover_capacity.current"))
			require.Equal(t, tc.wantReserved, metricDataPoints(metrics, "vcenter.cluster.ha.failover_capacity.reserved"))
		})
	}
}
