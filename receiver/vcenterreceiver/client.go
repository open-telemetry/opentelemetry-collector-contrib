// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package vcenterreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/vcenterreceiver"

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vmware/govmomi/fault"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/performance"
	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/soap"
	vt "github.com/vmware/govmomi/vim25/types"
	"github.com/vmware/govmomi/vsan"
	"github.com/vmware/govmomi/vsan/types"
	"go.uber.org/zap"
)

// vcenterClient is a client that collects data from a vCenter endpoint.
type vcenterClient struct {
	logger         *zap.Logger
	sessionManager *session.Manager
	vimDriver      *vim25.Client
	vsanDriver     *vsan.Client
	finder         *find.Finder
	pm             *performance.Manager
	vm             *view.Manager
	cfg            *Config
}

var newVcenterClient = defaultNewVcenterClient

func defaultNewVcenterClient(l *zap.Logger, c *Config) *vcenterClient {
	return &vcenterClient{
		logger: l,
		cfg:    c,
	}
}

// applyProxy points the transport at the configured proxy. When proxy_url is
// unset the transport keeps govmomi's default of http.ProxyFromEnvironment.
func applyProxy(transport *http.Transport, proxyURL string) error {
	if proxyURL == "" {
		return nil
	}

	parsed, err := url.Parse(proxyURL)
	if err != nil {
		return fmt.Errorf("unable to parse proxy_url %s: %w", proxyURL, err)
	}
	transport.Proxy = http.ProxyURL(parsed)

	// net/http hands govmomi's DialTLSContext the proxy's address when the proxy
	// speaks https, and that hook reuses TLSClientConfig as-is, so the vCenter
	// tls settings would be verified against the proxy's certificate. It only
	// adds a thumbprint fallback this receiver never configures.
	transport.DialTLSContext = nil

	return nil
}

// EnsureConnection will establish a connection to the vSphere SDK if not already established
func (vc *vcenterClient) EnsureConnection(ctx context.Context) error {
	if vc.sessionManager != nil {
		// SessionIsActive needs the Sessions.ValidateSession privilege, which a read-only user
		// lacks, and ESXi does not implement it. Reading the current session needs neither.
		// UserSession returns no error and no session when the session has expired, and
		// ManagedObjectNotFound when the session no longer exists on the server, as govmomi's
		// session cache treats it. Any other error may be transient, so it is returned instead of
		// logging in again and leaking the session.
		userSession, err := vc.sessionManager.UserSession(ctx)
		if err != nil && !fault.Is(err, &vt.ManagedObjectNotFound{}) {
			return fmt.Errorf("unable to check the vSphere SDK session: %w", err)
		}
		if userSession != nil {
			return nil
		}
	}

	sdkURL, err := vc.cfg.SDKUrl()
	if err != nil {
		return err
	}

	soapClient := soap.NewClient(sdkURL, vc.cfg.ClientConfig.Insecure)
	// The vSAN client below reuses this transport, so both drivers are covered.
	if proxyErr := applyProxy(soapClient.DefaultTransport(), vc.cfg.ProxyURL); proxyErr != nil {
		return proxyErr
	}

	tlsCfg, err := vc.cfg.ClientConfig.LoadTLSConfig(ctx)
	if err != nil {
		return err
	}
	if tlsCfg != nil {
		soapClient.DefaultTransport().TLSClientConfig = tlsCfg
	}

	client, err := vim25.NewClient(ctx, soapClient)
	if err != nil {
		return fmt.Errorf("unable to connect to vSphere SDK on listed endpoint: %w", err)
	}

	sessionManager := session.NewManager(client)

	user := url.UserPassword(vc.cfg.Username, string(vc.cfg.Password))
	err = sessionManager.Login(ctx, user)
	if err != nil {
		return fmt.Errorf("unable to login to vcenter sdk: %w", err)
	}
	vc.sessionManager = sessionManager
	vc.vimDriver = client
	vc.finder = find.NewFinder(vc.vimDriver)
	vc.pm = performance.NewManager(vc.vimDriver)
	vc.vm = view.NewManager(vc.vimDriver)
	vsanDriver, err := vsan.NewClient(ctx, vc.vimDriver)
	if err != nil {
		vc.logger.Info(fmt.Errorf("could not create VSAN client: %w", err).Error())
	} else {
		vc.vsanDriver = vsanDriver
	}
	return nil
}

// Disconnect will logout of the authenticated session
func (vc *vcenterClient) Disconnect(ctx context.Context) error {
	if vc.sessionManager != nil {
		return vc.sessionManager.Logout(ctx)
	}
	return nil
}

func (vc *vcenterClient) destroyContainerView(ctx context.Context, v *view.ContainerView) {
	if err := v.Destroy(ctx); err != nil {
		vc.logger.Debug("Failed to destroy vSphere container view", zap.Error(err))
	}
}

// Datacenters returns the Datacenters of the vSphere SDK
func (vc *vcenterClient) Datacenters(ctx context.Context) ([]mo.Datacenter, error) {
	v, err := vc.vm.CreateContainerView(ctx, vc.vimDriver.ServiceContent.RootFolder, []string{"Datacenter"}, true)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve Datacenters: %w", err)
	}
	defer vc.destroyContainerView(ctx, v)

	var datacenters []mo.Datacenter
	err = v.Retrieve(ctx, []string{"Datacenter"}, []string{
		"name",
	}, &datacenters)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve Datacenters: %w", err)
	}

	return datacenters, nil
}

// Datastores returns the Datastores of the vSphere SDK
func (vc *vcenterClient) Datastores(ctx context.Context, containerMoRef vt.ManagedObjectReference) ([]mo.Datastore, error) {
	v, err := vc.vm.CreateContainerView(ctx, containerMoRef, []string{"Datastore"}, true)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve Datastores: %w", err)
	}
	defer vc.destroyContainerView(ctx, v)

	var datastores []mo.Datastore
	err = v.Retrieve(ctx, []string{"Datastore"}, []string{
		"name",
		"summary.capacity",
		"summary.freeSpace",
		"summary.maintenanceMode",
		"triggeredAlarmState",
	}, &datastores)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve Datastores: %w", err)
	}

	return datastores, nil
}

// ComputeResources returns the ComputeResources (& ClusterComputeResources) of the vSphere SDK
func (vc *vcenterClient) ComputeResources(ctx context.Context, containerMoRef vt.ManagedObjectReference) ([]mo.ComputeResource, error) {
	v, err := vc.vm.CreateContainerView(ctx, containerMoRef, []string{"ComputeResource"}, true)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve ComputeResources (& ClusterComputeResources): %w", err)
	}
	defer vc.destroyContainerView(ctx, v)

	var computes []mo.ComputeResource
	err = v.Retrieve(ctx, []string{"ComputeResource"}, []string{
		"name",
		"datastore",
		"host",
		"summary",
		"configurationEx",
	}, &computes)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve ComputeResources (& ClusterComputeResources): %w", err)
	}

	return computes, nil
}

// HostSystems returns the HostSystems of the vSphere SDK
func (vc *vcenterClient) HostSystems(ctx context.Context, containerMoRef vt.ManagedObjectReference) ([]mo.HostSystem, error) {
	v, err := vc.vm.CreateContainerView(ctx, containerMoRef, []string{"HostSystem"}, true)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve HostSystems: %w", err)
	}
	defer vc.destroyContainerView(ctx, v)

	var hosts []mo.HostSystem
	err = v.Retrieve(ctx, []string{"HostSystem"}, []string{
		"name",
		"runtime.powerState",
		"runtime.connectionState",
		"summary.hardware.memorySize",
		"summary.hardware.numCpuCores",
		"summary.hardware.cpuMhz",
		"config.vsanHostConfig.clusterInfo.nodeUuid",
		"summary.quickStats.overallMemoryUsage",
		"summary.quickStats.overallCpuUsage",
		"summary.quickStats.uptime",
		"summary.overallStatus",
		"triggeredAlarmState",
		"vm",
		"parent",
	}, &hosts)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve HostSystems: %w", err)
	}

	return hosts, nil
}

// ResourcePools returns the ResourcePools (&VirtualApps) of the vSphere SDK
func (vc *vcenterClient) ResourcePools(ctx context.Context, containerMoRef vt.ManagedObjectReference) ([]mo.ResourcePool, error) {
	v, err := vc.vm.CreateContainerView(ctx, containerMoRef, []string{"ResourcePool"}, true)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve ResourcePools (&VirtualApps): %w", err)
	}
	defer vc.destroyContainerView(ctx, v)

	var rps []mo.ResourcePool
	err = v.Retrieve(ctx, []string{"ResourcePool"}, []string{
		"summary",
		"name",
		"owner",
		"vm",
	}, &rps)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve ResourcePools (&VirtualApps): %w", err)
	}

	return rps, nil
}

// VMS returns the VirtualMachines of the vSphere SDK
func (vc *vcenterClient) VMs(ctx context.Context, containerMoRef vt.ManagedObjectReference) ([]mo.VirtualMachine, error) {
	v, err := vc.vm.CreateContainerView(ctx, containerMoRef, []string{"VirtualMachine"}, true)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve VMs: %w", err)
	}
	defer vc.destroyContainerView(ctx, v)

	var vms []mo.VirtualMachine
	err = v.Retrieve(ctx, []string{"VirtualMachine"}, []string{
		"name",
		"config.hardware.numCPU",
		"config.instanceUuid",
		"config.template",
		"runtime.powerState",
		"runtime.maxCpuUsage",
		"summary.quickStats.guestMemoryUsage",
		"summary.quickStats.balloonedMemory",
		"summary.quickStats.swappedMemory",
		"summary.quickStats.ssdSwappedMemory",
		"summary.quickStats.overallCpuUsage",
		"summary.quickStats.overallCpuReadiness",
		"summary.overallStatus",
		"summary.config.memorySizeMB",
		"summary.storage.committed",
		"summary.storage.uncommitted",
		"summary.runtime.host",
		"resourcePool",
		"parentVApp",
	}, &vms)
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve VMs: %w", err)
	}

	return vms, nil
}

// DatacenterInventoryListObjects returns the Datacenters (with populated InventoryLists) of the vSphere SDK
func (vc *vcenterClient) DatacenterInventoryListObjects(ctx context.Context) ([]*object.Datacenter, error) {
	dcs, err := vc.finder.DatacenterList(ctx, "*")
	if err != nil {
		return nil, fmt.Errorf("unable to retrieve Datacenters with InventoryLists: %w", err)
	}

	return dcs, nil
}

// ResourcePoolInventoryListObjects returns the ResourcePools (with populated InventoryLists) of the vSphere SDK
func (vc *vcenterClient) ResourcePoolInventoryListObjects(
	ctx context.Context,
	dcs []*object.Datacenter,
) ([]*object.ResourcePool, error) {
	allRPools := []*object.ResourcePool{}
	for _, dc := range dcs {
		vc.finder.SetDatacenter(dc)
		rps, err := vc.finder.ResourcePoolList(ctx, "*")
		var notFoundErr *find.NotFoundError
		if err != nil && !errors.As(err, &notFoundErr) {
			return nil, fmt.Errorf("unable to retrieve ResourcePools with InventoryLists for datacenter %s: %w", dc.InventoryPath, err)
		}
		allRPools = append(allRPools, rps...)
	}

	return allRPools, nil
}

// VAppInventoryListObjects returns the vApps (with populated InventoryLists) of the vSphere SDK
func (vc *vcenterClient) VAppInventoryListObjects(
	ctx context.Context,
	dcs []*object.Datacenter,
) ([]*object.VirtualApp, error) {
	allVApps := []*object.VirtualApp{}
	for _, dc := range dcs {
		vc.finder.SetDatacenter(dc)
		vApps, err := vc.finder.VirtualAppList(ctx, "*")
		if err == nil {
			allVApps = append(allVApps, vApps...)
			continue
		}

		if _, ok := errors.AsType[*find.NotFoundError](err); !ok {
			return nil, fmt.Errorf("unable to retrieve vApps with InventoryLists for datacenter %s: %w", dc.InventoryPath, err)
		}
	}

	return allVApps, nil
}

// perfMetricsQueryResult contains performance metric related data
type perfMetricsQueryResult struct {
	// Contains performance metrics keyed by MoRef string
	resultsByRef map[string]*performance.EntityMetric
}

// PerfMetricsQuery returns the requested performance metrics for the requested resources
// over a given sample interval and sample count
func (vc *vcenterClient) PerfMetricsQuery(
	ctx context.Context,
	spec vt.PerfQuerySpec,
	names []string,
	objs []vt.ManagedObjectReference,
) (*perfMetricsQueryResult, error) {
	if vc.pm == nil {
		return &perfMetricsQueryResult{}, nil
	}
	vc.pm.Sort = true
	batchSize := vc.batchSizeForMetrics(len(names))
	if batchSize <= 0 || batchSize >= len(objs) {
		batchSize = max(len(objs), 1)
	}

	resultsByRef := map[string]*performance.EntityMetric{}
	for batchChunk := range slices.Chunk(objs, batchSize) {
		batch := slices.Clone(batchChunk)
		for len(batch) > 0 {
			sample, err := vc.pm.SampleByName(ctx, spec, names, batch)
			if err == nil {
				result, metricErr := vc.pm.ToMetricSeries(ctx, sample)
				if metricErr != nil {
					return nil, metricErr
				}

				for i := range result {
					resultsByRef[result[i].Entity.Value] = &result[i]
				}
				break
			}

			// Try to find if a specific object caused the batch to fail
			var f *soap.Fault
			for faultErr := err; faultErr != nil; faultErr = errors.Unwrap(faultErr) {
				if soap.IsSoapFault(faultErr) {
					f = soap.ToSoapFault(faultErr)
					break
				}
			}

			if f != nil && f.Detail.Fault != nil {
				if notFound, ok := f.Detail.Fault.(*vt.ManagedObjectNotFound); ok {
					vc.logger.Debug("Object not found during perf metric query, removing from batch and retrying", zap.String("obj", notFound.Obj.Value))
					batch = slices.DeleteFunc(batch, func(ref vt.ManagedObjectReference) bool {
						return ref.Value == notFound.Obj.Value
					})
					continue
				}
			}

			// Batch query failed for an unhandled reason -- fall back to querying objects one at a time.
			var errs []error
			for _, obj := range batch {
				singleSample, singleErr := vc.pm.SampleByName(ctx, spec, names, []vt.ManagedObjectReference{obj})
				if singleErr != nil {
					errs = append(errs, fmt.Errorf("failed to collect perf metric for object %s: %w", obj.Value, singleErr))
					continue
				}

				singleResult, singleErr := vc.pm.ToMetricSeries(ctx, singleSample)
				if singleErr != nil {
					errs = append(errs, fmt.Errorf("failed to convert perf metric for object %s: %w", obj.Value, singleErr))
					continue
				}

				for i := range singleResult {
					resultsByRef[singleResult[i].Entity.Value] = &singleResult[i]
				}
			}
			if len(errs) > 0 {
				vc.logger.Debug("Batch perf metrics query failed, fell back to single queries with errors", zap.Error(errors.Join(errs...)))
			}
			break
		}
	}

	return &perfMetricsQueryResult{
		resultsByRef: resultsByRef,
	}, nil
}

func (vc *vcenterClient) batchSizeForMetrics(numMetrics int) int {
	if vc.cfg == nil {
		return 0
	}
	limit := vc.cfg.MaxQueryMetrics
	if limit <= 0 || numMetrics == 0 {
		return 0
	}
	return limit / numMetrics
}

// vSANQueryResults contains all returned vSAN metric related data
type vSANQueryResults struct {
	// Contains vSAN metric data keyed by UUID string
	MetricResultsByUUID map[string]*vSANMetricResults
}

// vSANMetricResults contains vSAN metric related data for a single resource
type vSANMetricResults struct {
	// Contains UUID info for related resource
	UUID string
	// Contains returned metric value info for all metrics
	MetricDetails []*vSANMetricDetails
}

// vSANMetricDetails contains vSAN metric data for a single metric
type vSANMetricDetails struct {
	// Contains the metric label
	MetricLabel string
	// Contains the metric interval in seconds
	Interval int32
	// Contains timestamps for all metric values
	Timestamps []*time.Time
	// Contains all values for vSAN metric label
	Values []int64
}

// vSANQueryType represents the type of VSAN query
type vSANQueryType string

const (
	vSANQueryTypeClusters        vSANQueryType = "cluster-domclient:*"
	vSANQueryTypeHosts           vSANQueryType = "host-domclient:*"
	vSANQueryTypeVirtualMachines vSANQueryType = "virtual-machine:*"
)

// getLabelsForQueryType returns the appropriate labels for each query type
func (*vcenterClient) getLabelsForQueryType(queryType vSANQueryType) []string {
	switch queryType {
	case vSANQueryTypeClusters:
		return []string{
			"iopsRead", "iopsWrite", "throughputRead", "throughputWrite",
			"latencyAvgRead", "latencyAvgWrite", "congestion",
		}
	case vSANQueryTypeHosts:
		return []string{
			"iopsRead", "iopsWrite", "throughputRead", "throughputWrite",
			"latencyAvgRead", "latencyAvgWrite", "congestion", "clientCacheHitRate",
		}
	case vSANQueryTypeVirtualMachines:
		return []string{
			"iopsRead", "iopsWrite", "throughputRead", "throughputWrite",
			"latencyRead", "latencyWrite",
		}
	default:
		return []string{}
	}
}

// VSANClusters returns back cluster vSAN performance metrics
func (vc *vcenterClient) VSANClusters(
	ctx context.Context,
	clusterRefs []*vt.ManagedObjectReference,
) (*vSANQueryResults, error) {
	results, err := vc.vSANQuery(ctx, vSANQueryTypeClusters, clusterRefs)
	err = vc.handleVSANError(err, vSANQueryTypeClusters)
	return results, err
}

// VSANHosts returns host VSAN performance metrics for a group of clusters
func (vc *vcenterClient) VSANHosts(
	ctx context.Context,
	clusterRefs []*vt.ManagedObjectReference,
) (*vSANQueryResults, error) {
	results, err := vc.vSANQuery(ctx, vSANQueryTypeHosts, clusterRefs)
	err = vc.handleVSANError(err, vSANQueryTypeHosts)
	return results, err
}

// VSANVirtualMachines returns virtual machine vSAN performance metrics for a group of clusters
func (vc *vcenterClient) VSANVirtualMachines(
	ctx context.Context,
	clusterRefs []*vt.ManagedObjectReference,
) (*vSANQueryResults, error) {
	results, err := vc.vSANQuery(ctx, vSANQueryTypeVirtualMachines, clusterRefs)
	err = vc.handleVSANError(err, vSANQueryTypeVirtualMachines)
	return results, err
}

// vSANQuery performs a vSAN query for the specified type across all clusters
func (vc *vcenterClient) vSANQuery(
	ctx context.Context,
	queryType vSANQueryType,
	clusterRefs []*vt.ManagedObjectReference,
) (*vSANQueryResults, error) {
	allResults := vSANQueryResults{
		MetricResultsByUUID: map[string]*vSANMetricResults{},
	}

	for _, clusterRef := range clusterRefs {
		results, err := vc.vSANQueryByCluster(ctx, queryType, clusterRef)
		if err != nil {
			return &allResults, err
		}

		maps.Copy(allResults.MetricResultsByUUID, results.MetricResultsByUUID)
	}

	return &allResults, nil
}

// vSANQueryByCluster performs a vSAN query for the specified type for one cluster
func (vc *vcenterClient) vSANQueryByCluster(
	ctx context.Context,
	queryType vSANQueryType,
	clusterRef *vt.ManagedObjectReference,
) (*vSANQueryResults, error) {
	queryResults := vSANQueryResults{
		MetricResultsByUUID: map[string]*vSANMetricResults{},
	}
	// Not all vCenters support vSAN so just return an empty result
	if vc.vsanDriver == nil {
		return &queryResults, nil
	}

	now := time.Now()
	querySpec := []types.VsanPerfQuerySpec{
		{
			EntityRefId: string(queryType),
			StartTime:   &now,
			EndTime:     &now,
			Labels:      vc.getLabelsForQueryType(queryType),
		},
	}
	rawResults, err := vc.vsanDriver.VsanPerfQueryPerf(ctx, clusterRef, querySpec)
	if err != nil {
		return nil, fmt.Errorf("problem retrieving %s vSAN metrics for cluster %s: %w", queryType, clusterRef.Value, err)
	}

	queryResults.MetricResultsByUUID = map[string]*vSANMetricResults{}
	for _, rawResult := range rawResults {
		metricResults, err := vc.convertVSANResultToMetricResults(rawResult)
		if err != nil && metricResults != nil {
			return &queryResults, fmt.Errorf("problem processing %s [%s] vSAN metrics for cluster %s: %w", queryType, metricResults.UUID, clusterRef.Value, err)
		}
		if err != nil {
			return &queryResults, fmt.Errorf("problem processing %s vSAN metrics for cluster %s: %w", queryType, clusterRef.Value, err)
		}

		queryResults.MetricResultsByUUID[metricResults.UUID] = metricResults
	}
	return &queryResults, nil
}

func (vc *vcenterClient) handleVSANError(
	err error,
	queryType vSANQueryType,
) error {
	faultErr := errors.Unwrap(err)
	if faultErr == nil {
		return err
	}
	if !soap.IsSoapFault(faultErr) {
		return err
	}

	fault := soap.ToSoapFault(faultErr)
	msg := fault.String

	if fault.Detail.Fault != nil {
		msg = reflect.TypeOf(fault.Detail.Fault).Name()
	}
	switch msg {
	case "NotSupported":
		vc.logger.Debug(fmt.Sprintf("%s vSAN metrics not supported: %s", queryType, err.Error()))
		return nil
	case "NotFound":
		vc.logger.Debug(fmt.Sprintf("no %s vSAN metrics found: %s", queryType, err.Error()))
		return nil
	default:
		return err
	}
}

func (vc *vcenterClient) convertVSANResultToMetricResults(vSANResult types.VsanPerfEntityMetricCSV) (*vSANMetricResults, error) {
	uuid, err := vc.uuidFromEntityRefID(vSANResult.EntityRefId)
	if err != nil {
		return nil, err
	}

	metricResults := vSANMetricResults{
		UUID:          uuid,
		MetricDetails: []*vSANMetricDetails{},
	}

	// The vSAN performance API returns an empty SampleInfo when an entity has no
	// recent performance data (e.g. a freshly provisioned cluster or a vSAN
	// performance service that is temporarily unavailable). Skip such entities
	// instead of failing the whole scrape cycle trying to parse an empty timestamp.
	if strings.TrimSpace(vSANResult.SampleInfo) == "" {
		return &metricResults, nil
	}

	// Parse all timestamps
	localZone, _ := time.Now().Local().Zone()
	timeStrings := strings.Split(vSANResult.SampleInfo, ",")
	timestamps := []time.Time{}
	for _, timeString := range timeStrings {
		// Assuming the collector is making the request in the same time zone as the localized response
		// from the vSAN API. Not a great assumption, but otherwise it will almost definitely be wrong
		// if we assume that it is UTC. There is precedent for this method at least.
		timestamp, err := time.Parse("2006-01-02 15:04:05 MST", fmt.Sprintf("%s %s", timeString, localZone))
		if err != nil {
			return &metricResults, fmt.Errorf("problem parsing timestamp from %s: %w", timeString, err)
		}

		timestamps = append(timestamps, timestamp)
	}

	// Parse all metrics
	for i := range vSANResult.Value {
		vSANValue := vSANResult.Value[i]
		metricDetails, err := vc.convertVSANValueToMetricDetails(vSANValue, timestamps)
		if err != nil {
			return &metricResults, err
		}

		metricResults.MetricDetails = append(metricResults.MetricDetails, metricDetails)
	}
	return &metricResults, nil
}

func (vc *vcenterClient) convertVSANValueToMetricDetails(
	vSANValue types.VsanPerfMetricSeriesCSV,
	timestamps []time.Time,
) (*vSANMetricDetails, error) {
	metricLabel := vSANValue.MetricId.Label
	metricInterval := vSANValue.MetricId.MetricsCollectInterval
	// If not found assume the interval is 5m
	if metricInterval == 0 {
		vc.logger.Warn(fmt.Sprintf("no interval found for vSAN metric [%s] so assuming 5m", metricLabel))
		metricInterval = 300
	}
	metricDetails := vSANMetricDetails{
		MetricLabel: metricLabel,
		Interval:    metricInterval,
		Timestamps:  []*time.Time{},
		Values:      []int64{},
	}
	valueStrings := strings.Split(vSANValue.Values, ",")
	if len(valueStrings) != len(timestamps) {
		return nil, fmt.Errorf("number of timestamps [%d] doesn't match number of values [%d] for metric %s", len(timestamps), len(valueStrings), metricLabel)
	}

	// Match up timestamps with metric values
	for i, valueString := range valueStrings {
		value, err := strconv.ParseInt(valueString, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("problem converting value [%s] for metric %s", valueString, metricLabel)
		}

		metricDetails.Timestamps = append(metricDetails.Timestamps, &timestamps[i])
		metricDetails.Values = append(metricDetails.Values, value)
	}

	return &metricDetails, nil
}

// uuidFromEntityRefID returns the UUID portion of the EntityRefId
func (*vcenterClient) uuidFromEntityRefID(id string) (string, error) {
	_, after, ok := strings.Cut(id, ":")
	if ok {
		uuid := after
		return uuid, nil
	}

	return "", fmt.Errorf("no ':' found in EntityRefId [%s] to parse UUID", id)
}
