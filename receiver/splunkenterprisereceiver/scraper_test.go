// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunkenterprisereceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/splunkenterprisereceiver"

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configauth"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/extension/extensionauth/extensionauthtest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper/scrapererror"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/splunkenterprisereceiver/internal/metadata"
)

// handler function for mock server
func mockIndexerThroughput(w http.ResponseWriter, _ *http.Request) {
	status := http.StatusOK
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"links":{},"origin":"https://somehost:8089/services/server/introspection/indexer","updated":"2023-07-31T21:41:07+00:00","generator":{"build":"82c987350fde","version":"9.0.1"},"entry":[{"name":"indexer","id":"https://34.213.134.166:8089/services/server/introspection/indexer/indexer","updated":"1970-01-01T00:00:00+00:00","links":{"alternate":"/services/server/introspection/indexer/indexer","list":"/services/server/introspection/indexer/indexer","edit":"/services/server/introspection/indexer/indexer"},"author":"system","acl":{"app":"","can_list":true,"can_write":true,"modifiable":false,"owner":"system","perms":{"read":["admin","splunk-system-role"],"write":["admin","splunk-system-role"]},"removable":false,"sharing":"system"},"content":{"average_KBps":25.579690815904478,"eai:acl":null,"reason":"","status":"normal"}}],"paging":{"total":1,"perPage":30,"offset":0},"messages":[]}`))
}

func mockIndexesExtended(w http.ResponseWriter, _ *http.Request) {
	status := http.StatusOK
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"links":{},"origin":"https://somehost:8089/services/data/indexes-extended","updated":"2023-09-18T13:17:38+00:00","generator":{"build":"82c987350fde","version":"9.0.1"},"entry":[{"name":"_audit","id":"https://somehost:8089/servicesNS/nobody/system/data/indexes-extended/_audit","updated":"2023-09-18T13:17:38+00:00","links":{"alternate":"/servicesNS/nobody/system/data/indexes-extended/_audit","list":"/servicesNS/nobody/system/data/indexes-extended/_audit"},"author":"nobody","acl":{"app":"system","can_list":true,"can_write":true,"modifiable":false,"owner":"nobody","perms":{"read":["*"],"write":[]},"removable":false,"sharing":"system"},"content":{"archiver.enableDataArchive":false,"archiver.maxDataArchiveRetentionPeriod":0,"assureUTF8":false,"bucketMerge.maxMergeSizeMB":1000,"bucketMerge.maxMergeTimeSpanSecs":7776000,"bucketMerge.minMergeSizeMB":750,"bucketMerging":false,"bucketRebuildMemoryHint":0,"bucket_dirs":{"cold":{"capacity":"0.000"},"home":{"capacity":"0.000","event_count":"107267027","event_max_time":"1695042546","event_min_time":"1663795123","hot_bucket_count":"1","warm_bucket_count":"50","warm_bucket_size":"19641.027"},"thawed":null},"coldPath":"$SPLUNK_DB/audit/colddb","coldPath.maxDataSizeMB":0,"coldPath_expanded":"/opt/splunk/var/lib/splunk/audit/colddb","coldToFrozenDir":"","coldToFrozenScript":"","compressRawdata":true,"currentDBSizeMB":"19855","datamodel_summary_size":"1342.055","datatype":"event","defaultDatabase":"main","disabled":false,"eai:acl":null,"enableDataIntegrityControl":false,"enableOnlineBucketRepair":true,"enableRealtimeSearch":true,"enableTsidxReduction":false,"federated.dataset":"","federated.provider":"","fileSystemExecutorWorkers":5,"frozenTimePeriodInSecs":188697600,"homePath":"$SPLUNK_DB/audit/db","homePath.maxDataSizeMB":0,"homePath_expanded":"/opt/splunk/var/lib/splunk/audit/db","hotBucketStreaming.deleteHotsAfterRestart":false,"hotBucketStreaming.extraBucketBuildingCmdlineArgs":null,"hotBucketStreaming.removeRemoteSlicesOnRoll":false,"hotBucketStreaming.reportStatus":false,"hotBucketStreaming.sendSlices":false,"hotBucketTimeRefreshInterval":10,"indexThreads":"auto","isInternal":true,"isReady":true,"isVirtual":false,"journalCompression":"zstd","lastChanceIndex":null,"lastInitSequenceNumber":1,"lastInitTime":1694724553,"maxBloomBackfillBucketAge":"30d","maxBucketSizeCacheEntries":0,"maxConcurrentOptimizes":6,"maxDataSize":"auto","maxGlobalDataSizeMB":0,"maxGlobalRawDataSizeMB":0,"maxHotBuckets":"auto","maxHotIdleSecs":0,"maxHotSpanSecs":7776000,"maxMemMB":5,"maxMetaEntries":1000000,"maxRunningProcessGroups":8,"maxRunningProcessGroupsLowPriority":1,"maxTime":"2023-09-18T13:17:35+0000","maxTimeUnreplicatedNoAcks":300,"maxTimeUnreplicatedWithAcks":60,"maxTotalDataSizeMB":500000,"maxWarmDBCount":300,"memPoolMB":"auto","metric.compressionBlockSize":1024,"metric.enableFloatingPointCompression":true,"metric.maxHotBuckets":"auto","metric.splitByIndexKeys":"","metric.stubOutRawdataJournal":true,"metric.timestampResolution":"s","metric.tsidxTargetSizeMB":1500,"minHotIdleSecsBeforeForceRoll":0,"minRawFileSyncSecs":"disable","minStreamGroupQueueSize":2000,"minTime":"2022-09-21T21:18:43+0000","name":"_audit","partialServiceMetaPeriod":0,"processTrackerServiceInterval":1,"quarantineFutureSecs":2592000,"quarantinePastSecs":77760000,"rawChunkSizeBytes":131072,"repFactor":0,"rotatePeriodInSecs":60,"rtRouterQueueSize":null,"rtRouterThreads":null,"selfStorageThreads":null,"serviceInactiveIndexesPeriod":60,"serviceMetaPeriod":25,"serviceOnlyAsNeeded":true,"serviceSubtaskTimingPeriod":30,"splitByIndexKeys":"","streamingTargetTsidxSyncPeriodMsec":5000,"summaryHomePath_expanded":"/opt/splunk/var/lib/splunk/audit/summary","suppressBannerList":"","suspendHotRollByDeleteQuery":false,"sync":0,"syncMeta":true,"thawedPath":"$SPLUNK_DB/audit/thaweddb","thawedPath_expanded":"/opt/splunk/var/lib/splunk/audit/thaweddb","throttleCheckPeriod":15,"timePeriodInSecBeforeTsidxReduction":604800,"totalEventCount":108411855,"total_bucket_count":"51","total_capacity":"500000.000","total_event_count":"107267027","total_raw_size":"67544.059","total_size":"19854.039","tsidxDedupPostingsListMaxTermsLimit":8388608,"tsidxReductionCheckPeriodInSec":600,"tsidxTargetSizeMB":1500,"tsidxWritingLevel":null,"tstatsHomePath":"volume:_splunk_summaries/audit/datamodel_summary","tstatsHomePath_expanded":"/opt/splunk/var/lib/splunk/audit/datamodel_summary","waitPeriodInSecsForManifestWrite":60,"warmToColdScript":""}}],"paging":{"total":40,"perPage":1,"offset":0},"messages":[]}`))
}

func mockIntrospectionQueues(w http.ResponseWriter, _ *http.Request) {
	status := http.StatusOK
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"links":{},"origin":"https://somehost:8089/services/server/introspection/queues","updated":"2023-09-18T13:37:45+00:00","generator":{"build":"82c987350fde","version":"9.0.1"},"entry":[{"name":"AEQ","id":"https://somehost:8089/services/server/introspection/queues/AEQ","updated":"1970-01-01T00:00:00+00:00","links":{"alternate":"/services/server/introspection/queues/AEQ","list":"/services/server/introspection/queues/AEQ","edit":"/services/server/introspection/queues/AEQ"},"author":"system","acl":{"app":"","can_list":true,"can_write":true,"modifiable":false,"owner":"system","perms":{"read":["admin","splunk-system-role"],"write":["admin","splunk-system-role"]},"removable":false,"sharing":"system"},"content":{"cntr_1_lookback_time":60,"cntr_2_lookback_time":600,"cntr_3_lookback_time":900,"current_size":1,"current_size_bytes":100,"eai:acl":null,"largest_size":3,"max_size_bytes":512000,"sampling_interval":1,"smallest_size":0,"value_cntr1_size_bytes_lookback":0,"value_cntr1_size_lookback":0,"value_cntr2_size_bytes_lookback":0,"value_cntr2_size_lookback":0,"value_cntr3_size_bytes_lookback":0,"value_cntr3_size_lookback":0}}],"paging":{"total":13,"perPage":1,"offset":0},"messages":[]}`))
}

func mockDispatchArtifacts(w http.ResponseWriter, _ *http.Request) {
	status := http.StatusOK
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"links":{},"origin":"https://somehost:8089/services/server/status/dispatch-artifacts","updated":"2024-10-24T04:46:47+00:00","generator":{"build":"05775df3af30","version":"9.2.2406.108"},"entry":[{"name":"result","id":"https://somehost:8089/services/server/status/dispatch-artifacts/result","updated":"1970-01-01T00:00:00+00:00","links":{"alternate":"/services/server/status/dispatch-artifacts/result","list":"/services/server/status/dispatch-artifacts/result"},"author":"system","acl":{"app":"","can_list":true,"can_write":true,"modifiable":false,"owner":"system","perms":{"read":["*"],"write":[]},"removable":false,"sharing":"system"},"content":{"adhoc_count":"","adhoc_size_mb":"","adhoc_subsearch_count":"0","adhoc_subsearch_size_mb":"0","cached_job_status_info_csv_size_mb":"0","cached_job_status_status_csv_size_mb":"0","cached_job_status_total_entries":"20","completed_count":"20","completed_size_mb":"2","count_summary":"1","disk_usage_MB":"2","eai:acl":null,"incomple_count":"0","incomple_size_mb":"0","invalid_count":"1","remote_count":"0","remote_mb":"0","rsa_count":"0","rsa_scheduled_count":"0","rsa_scheduled_size_mb":"0","rsa_size_mb":"0","scheduled_count":"13","scheduled_size_mb":"1","scheduled_subsearch_count":"0","scheduled_subsearch_size_mb":"0","ss_count":"7","status_cache_info_csv_size_mb":"0","status_cache_status_csv_size_mb":"0","status_cache_total_entries":"20","temp_dispatch_count":"0","temp_dispatch_size_mb":"0","top_apps":{"0":{"splunk_instrumentation":"6"},"1":{"search":"1"}},"top_named_searches":null,"top_users":{"0":{"splunk-system-user":"6"},"1":{"internal_observability":"1"}},"total_count":"7"}}],"paging":{"total":1,"perPage":30,"offset":0},"messages":[]}`))
}

func mockIndexerClusterMangerStatus(w http.ResponseWriter, _ *http.Request) {
	status := http.StatusOK
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"links":{},"origin":"https://somehost:8089/services/cluster/manager/status","updated":"2025-03-27T22:21:40+00:00","generator":{"build":"b10ab43f821f","version":"9.3.2408.109"},"entry":[{"name":"master","id":"https://somehost:8089/services/cluster/manager/status/master","updated":"1970-01-01T00:00:00+00:00","links":{"alternate":"/services/cluster/manager/status/master","list":"/services/cluster/manager/status/master"},"author":"system","acl":{"app":"","can_list":true,"can_write":true,"modifiable":false,"owner":"system","perms":{"read":["admin","index-manager","internal_ops_admin","splunk-system-role"],"write":["admin","index-manager","internal_ops_admin","splunk-system-role"]},"removable":false,"sharing":"system"},"content":{"available_sites":"[site11, site12, site13]","decommission_force_timeout":"0","eai:acl":null,"ha_mode":"Disabled","maintenance_mode":false,"messages":"","multisite":true,"peers":{},"restart_inactivity_timeout":"0","restart_progress":{"done":[],"failed":[],"in_progress":[],"skipped":[],"to_be_restarted":[]},"rolling_restart_flag":false,"rolling_restart_or_upgrade":false,"rolling_restart_type":"None","searchable_rolling":false,"service_ready_flag":true}}],"paging":{"total":1,"perPage":30,"offset":0},"messages":[]}
`))
}

// first call to jobs api which gets the jobid
func mockJobsSearch(w http.ResponseWriter, r *http.Request) {
	status := http.StatusCreated
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write(getJobsSearchResponse(r))
}

// second call to jobs api which includes a jobid
func mockJobsSearchGetResponse(w http.ResponseWriter, r *http.Request) {
	status := http.StatusOK
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write(lookupSearchJobReturn(r))
}

// this returns a jobid associated with the specific body
func getJobsSearchResponse(r *http.Request) []byte {
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		return []byte(`error`)
	}
	defer r.Body.Close()

	switch string(bodyBytes) {
	case searchDict[`SplunkIndexerCpuSeconds`]:
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><response><sid>1</sid></response>`)
	case searchDict[`SplunkIoAvgIops`]:
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><response><sid>2</sid></response>`)
	case searchDict[`SplunkSchedulerAvgRunTime`]:
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><response><sid>3</sid></response>`)
	case searchDict[`SplunkLicenseIndexUsageSearch`]:
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><response><sid>4</sid></response>`)
	default:
		return []byte(`error`)
	}
}

// this is for when you send in a jobid and wish to read the actual search
// response
func lookupSearchJobReturn(r *http.Request) []byte {
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		return []byte(`error`)
	}
	vals, err := url.ParseQuery(string(bodyBytes))
	if err != nil {
		return []byte(`error`)
	}

	switch r.URL.String() {
	case "/services/search/v2/jobs/1/results":
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><response><sid>some-id</sid><result><field k="host"><value><text>some-host</text></value></field><field k="service_cpu_seconds"><value><text>69.20</text></value></field></result></response>`)
	case "/services/search/v2/jobs/2/results":
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><response><sid>some-id</sid><result><field k="host"><value><text>some-host</text></value></field><field k="iops"><value><text>200400</text></value></field></result></response>`)
	case "/services/search/v2/jobs/3/results":
		return []byte(`<?xml version="1.0" encoding="UTF-8"?><response><sid>some-id</sid><result><field k="host"><value><text>some-host</text></value></field><field k="run_time_avg"><value><text>200.40</text></value></field></result></response>`)
	case "/services/search/v2/jobs/4/results": // this is the case in which we test pagination
		if vals.Get("offset") == "0" {
			return []byte(`<?xml version='1.0' encoding='UTF-8'?><results preview='0'><meta><fieldOrder><field summary.count="101" summary.dc="1" summary.numcount="0">By</field><field summary.count="101" summary.dc="1" summary.numcount="0">indexname</field></fieldOrder></meta><result offset='0'><field k='indexname'><value><text>some_val1</text></value></field><field k='By'><value><text>104</text></value></field></result><result offset='1'><field k='indexname'><value><text>some_val5</text></value></field><field k='By'><value><text>105</text></value></field></result></results>`)
		}
		return []byte(`<?xml version='1.0' encoding='UTF-8'?><results preview='0'><meta><fieldOrder><field summary.count="101" summary.dc="1" summary.numcount="0">By</field><field summary.count="101" summary.dc="1" summary.numcount="0">indexname</field></fieldOrder></meta><result offset='101'><field k='indexname'><value><text>some_val2</text></value></field><field k='By'><value><text>93</text></value></field></result></results>`)
	default:
		return []byte(`error`)
	}
}

// mock server create
func createMockServer() *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		url := r.URL.String()
		switch {
		case strings.EqualFold(url, "/services/server/introspection/indexer?output_mode=json"):
			mockIndexerThroughput(w, r)
		case strings.EqualFold(url, "/services/data/indexes-extended?output_mode=json&count=-1"):
			mockIndexesExtended(w, r)
		case strings.EqualFold(url, "/services/server/introspection/queues?output_mode=json&count=-1"):
			mockIntrospectionQueues(w, r)
		case strings.EqualFold(url, "/services/server/status/dispatch-artifacts?output_mode=json&count=-1"):
			mockDispatchArtifacts(w, r)
		case strings.EqualFold(url, "/services/cluster/manager/status?output_mode=json"):
			mockIndexerClusterMangerStatus(w, r)
		case strings.EqualFold(url, "/services/search/v2/jobs/"):
			mockJobsSearch(w, r)
		case strings.Contains(url, "results"):
			mockJobsSearchGetResponse(w, r)
		default:
			http.NotFoundHandler().ServeHTTP(w, r)
		}
	}))
	return ts
}

func createConfig(ts *httptest.Server, badConfig bool) *Config {
	var endpoint string
	if badConfig {
		endpoint = "12345"
	} else {
		endpoint = ts.URL
	}
	metricsCfg := metadata.NewDefaultMetricsBuilderConfig()
	// in the future add more metrics
	metricsCfg.Metrics.SplunkHealth.Enabled = false
	metricsCfg.Metrics.SplunkIndexerThroughput.Enabled = true
	metricsCfg.Metrics.SplunkDataIndexesExtendedTotalSize.Enabled = true
	metricsCfg.Metrics.SplunkDataIndexesExtendedEventCount.Enabled = true
	metricsCfg.Metrics.SplunkDataIndexesExtendedBucketCount.Enabled = true
	metricsCfg.Metrics.SplunkDataIndexesExtendedRawSize.Enabled = true
	metricsCfg.Metrics.SplunkDataIndexesExtendedBucketEventCount.Enabled = true
	metricsCfg.Metrics.SplunkDataIndexesExtendedBucketHotCount.Enabled = true
	metricsCfg.Metrics.SplunkDataIndexesExtendedBucketWarmCount.Enabled = true
	metricsCfg.Metrics.SplunkServerIntrospectionQueuesCurrent.Enabled = true
	metricsCfg.Metrics.SplunkServerIntrospectionQueuesCurrentBytes.Enabled = true
	metricsCfg.Metrics.SplunkIndexerRollingrestartStatus.Enabled = true
	metricsCfg.Metrics.SplunkIndexerCPUTime.Enabled = true
	metricsCfg.Metrics.SplunkIoAvgIops.Enabled = true
	metricsCfg.Metrics.SplunkSchedulerAvgRunTime.Enabled = true
	metricsCfg.Metrics.SplunkServerSearchartifactsAdhoc.Enabled = true
	metricsCfg.Metrics.SplunkLicenseIndexUsage.Enabled = true
	idxEndpoint := confighttp.NewDefaultClientConfig()
	idxEndpoint.Endpoint = endpoint
	idxEndpoint.Auth = configoptional.Some(configauth.Config{AuthenticatorID: component.MustNewIDWithName("basicauth", "client")})
	shEndpoint := confighttp.NewDefaultClientConfig()
	shEndpoint.Endpoint = endpoint
	shEndpoint.Auth = configoptional.Some(configauth.Config{AuthenticatorID: component.MustNewIDWithName("basicauth", "client")})
	cmEndpoint := confighttp.NewDefaultClientConfig()
	cmEndpoint.Endpoint = endpoint
	cmEndpoint.Auth = configoptional.Some(configauth.Config{AuthenticatorID: component.MustNewIDWithName("basicauth", "client")})
	return &Config{
		IdxEndpoint: idxEndpoint,
		SHEndpoint:  shEndpoint,
		CMEndpoint:  cmEndpoint,
		ControllerConfig: scraperhelper.ControllerConfig{
			CollectionInterval: 10 * time.Second,
			InitialDelay:       1 * time.Second,
			Timeout:            11 * time.Second,
		},
		MetricsBuilderConfig: metricsCfg,
		VersionInfo:          false,
	}
}

func TestScraper(t *testing.T) {
	ts := createMockServer()
	defer ts.Close()

	cfg := createConfig(ts, false)
	host := &mockHost{
		extensions: map[component.ID]component.Component{
			component.MustNewIDWithName("basicauth", "client"): extensionauthtest.NewNopClient(),
		},
	}

	scraper := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	client, err := newSplunkEntClient(t.Context(), cfg, host, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	scraper.splunkClient = client

	actualMetrics, err := scraper.scrape(t.Context())
	require.NoError(t, err)

	expectedFile := filepath.Join("testdata", "scraper", "expected.yaml")
	// golden.WriteMetrics(t, expectedFile, actualMetrics) // run tests with this line whenever metrics are modified

	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)

	require.NoError(t, pmetrictest.CompareMetrics(expectedMetrics, actualMetrics, pmetrictest.IgnoreStartTimestamp(), pmetrictest.IgnoreTimestamp()))
}

func TestScrapeError(t *testing.T) {
	ts := createMockServer()
	defer ts.Close()

	cfg := createConfig(ts, true)

	host := &mockHost{
		extensions: map[component.ID]component.Component{
			component.MustNewIDWithName("basicauth", "client"): extensionauthtest.NewNopClient(),
		},
	}

	scraper := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	client, err := newSplunkEntClient(t.Context(), cfg, host, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)

	scraper.splunkClient = client

	_, err = scraper.scrape(t.Context())
	require.Error(t, err, "scrape failed")
	require.True(t, scrapererror.IsPartialScrapeError(err), "scrape error is PartialScrapeError")
}

func TestTraverseHealthDetailFeaturesEmitsAllColors(t *testing.T) {
	metricsCfg := metadata.NewDefaultMetricsBuilderConfig()
	scraper := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), &Config{MetricsBuilderConfig: metricsCfg})
	now := pcommon.NewTimestampFromTime(time.Now())

	scraper.traverseHealthDetailFeatures(healthDetails{
		Features: map[string]healthDetails{
			"search": {
				Health: "yellow",
				Features: map[string]healthDetails{
					"cache": {Health: "red"},
				},
			},
		},
	}, now, infoContent{Build: "build", Version: "version"})

	metrics := scraper.mb.Emit()
	require.Equal(t, 1, metrics.ResourceMetrics().Len())
	metric := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, "splunk.health", metric.Name())
	require.Equal(t, pmetric.MetricTypeSum, metric.Type())
	require.False(t, metric.Sum().IsMonotonic())
	require.Equal(t, 3, metric.Sum().DataPoints().Len())

	got := make(map[string]int64)
	for i := 0; i < metric.Sum().DataPoints().Len(); i++ {
		dp := metric.Sum().DataPoints().At(i)
		color, ok := dp.Attributes().Get("splunk.feature.health")
		require.True(t, ok)
		feature, ok := dp.Attributes().Get("splunk.feature")
		require.True(t, ok)
		got[feature.Str()+":"+color.Str()] = dp.IntValue()
	}
	require.Equal(t, map[string]int64{
		"search:green":  0,
		"search:yellow": 1,
		"search:red":    0,
	}, got)
}

func TestTraverseHealthDetailFeaturesRecursesWhenEnabled(t *testing.T) {
	metricsCfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg := &Config{MetricsBuilderConfig: metricsCfg, EnableHealthFeatureRecursion: true}
	scraper := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	now := pcommon.NewTimestampFromTime(time.Now())

	scraper.traverseHealthDetailFeatures(healthDetails{
		Features: map[string]healthDetails{
			"search": {
				Health: "yellow",
				Features: map[string]healthDetails{
					"cache": {Health: "red"},
				},
			},
		},
	}, now, infoContent{})

	metric := scraper.mb.Emit().ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0)
	require.Equal(t, 6, metric.Sum().DataPoints().Len())
	got := make(map[string]int64)
	for i := 0; i < metric.Sum().DataPoints().Len(); i++ {
		dp := metric.Sum().DataPoints().At(i)
		feature, ok := dp.Attributes().Get("splunk.feature")
		require.True(t, ok)
		color, ok := dp.Attributes().Get("splunk.feature.health")
		require.True(t, ok)
		got[feature.Str()+":"+color.Str()] = dp.IntValue()
	}
	require.Equal(t, map[string]int64{
		"search:green": 0, "search:yellow": 1, "search:red": 0,
		"cache:green": 0, "cache:yellow": 0, "cache:red": 1,
	}, got)
}

func TestScrapeHealthErrorsWhenServerInfoIsMissing(t *testing.T) {
	metricsCfg := metadata.NewDefaultMetricsBuilderConfig()
	cfg := &Config{MetricsBuilderConfig: metricsCfg}
	cfg.CMEndpoint.Endpoint = "http://localhost:8089"
	scraper := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	errs := make(chan error, 1)

	scraper.scrapeHealth(t.Context(), pcommon.NewTimestampFromTime(time.Now()), infoDict{typeCm: {}}, errs)
	require.EqualError(t, <-errs, "server info is missing for health metric")
}

func TestScrapeCustomSearchesUnconfiguredEndpoint(t *testing.T) {
	ts := createMockServer()
	defer ts.Close()

	host := &mockHost{
		extensions: map[component.ID]component.Component{
			component.MustNewIDWithName("basicauth", "client"): extensionauthtest.NewNopClient(),
		},
	}

	// Only the indexer endpoint is configured; search_head and cluster_master are not.
	idxEndpoint := confighttp.NewDefaultClientConfig()
	idxEndpoint.Endpoint = ts.URL
	idxEndpoint.Auth = configoptional.Some(configauth.Config{AuthenticatorID: component.MustNewIDWithName("basicauth", "client")})
	cfg := &Config{
		IdxEndpoint: idxEndpoint,
		ControllerConfig: scraperhelper.ControllerConfig{
			CollectionInterval: 10 * time.Second,
			Timeout:            11 * time.Second,
		},
		Searches: []SearchConfig{
			{
				SPL:    "index=_internal | stats count",
				Target: TargetSearchHead,
				Metrics: []MetricConfig{
					{MetricName: "test.metric", ValueColumn: "count", ValueType: MetricValueTypeInt},
				},
			},
		},
	}

	s := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	client, err := newSplunkEntClient(t.Context(), cfg, host, componenttest.NewNopTelemetrySettings())
	require.NoError(t, err)
	s.splunkClient = client

	errs := make(chan error, len(cfg.Searches))
	s.scrapeCustomSearches(t.Context(), pcommon.NewTimestampFromTime(time.Now()), nil, errs)
	close(errs)

	var collected []error
	for e := range errs {
		collected = append(collected, e)
	}
	require.Len(t, collected, 1)
	require.ErrorContains(t, collected[0], "\"search_head\" is not configured")
}

func TestIsTstatsCommand(t *testing.T) {
	tests := []struct {
		spl  string
		want bool
	}{
		{"| tstats count where index=_internal", true},
		{"| TSTATS count where index=_internal", true},
		{"| stats count", false},
		{"| search index=_internal", false},
		{"| rest index=_internal", false},
		{"| makeresults index=_internal", false},
	}
	for _, tt := range tests {
		t.Run(tt.spl, func(t *testing.T) {
			require.Equal(t, tt.want, isTstatsCommand(tt.spl))
		})
	}
}

func TestParseFieldsToRows(t *testing.T) {
	tests := []struct {
		name   string
		fields []*field
		want   []map[string]string
	}{
		{
			name:   "nil input",
			fields: nil,
			want:   nil,
		},
		{
			name:   "empty slice",
			fields: []*field{},
			want:   nil,
		},
		{
			name: "single row multiple fields",
			fields: []*field{
				{FieldName: "host", Value: "srv1"},
				{FieldName: "count", Value: "42"},
			},
			want: []map[string]string{{"host": "srv1", "count": "42"}},
		},
		{
			name: "two rows detected by field name repetition",
			fields: []*field{
				{FieldName: "host", Value: "srv1"},
				{FieldName: "count", Value: "10"},
				{FieldName: "host", Value: "srv2"},
				{FieldName: "count", Value: "420"},
			},
			want: []map[string]string{
				{"host": "srv1", "count": "10"},
				{"host": "srv2", "count": "420"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, parseFields(tt.fields))
		})
	}
}

func newTestScopeMetrics() pmetric.ScopeMetrics {
	return pmetric.NewMetrics().ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty()
}

func TestAppendSearchMetrics(t *testing.T) {
	now := pcommon.NewTimestampFromTime(time.Now())

	search := SearchConfig{
		Metrics: []MetricConfig{
			{
				MetricName:       "my.int.metric",
				ValueColumn:      "count",
				ValueType:        MetricValueTypeInt,
				AttributeColumns: []string{"host"},
				StaticAttributes: map[string]string{"env": "test"},
			},
			{
				MetricName:  "my.double.metric",
				ValueColumn: "rate",
				ValueType:   MetricValueTypeDouble,
			},
		},
	}

	t.Run("valid int and double values produce data points", func(t *testing.T) {
		fields := []*field{
			{FieldName: "host", Value: "srv1"},
			{FieldName: "count", Value: "96"},
			{FieldName: "rate", Value: "4.20"},
		}
		sm := newTestScopeMetrics()
		appendSearchMetrics(now, sm, search, fields)

		metrics := sm.Metrics()
		intDPs := metrics.At(0).Gauge().DataPoints()
		require.Equal(t, 1, intDPs.Len())
		require.Equal(t, int64(96), intDPs.At(0).IntValue())
		attrVal, ok := intDPs.At(0).Attributes().Get("host")
		require.True(t, ok)
		require.Equal(t, "srv1", attrVal.Str())
		envVal, ok := intDPs.At(0).Attributes().Get("env")
		require.True(t, ok)
		require.Equal(t, "test", envVal.Str())

		doubleDPs := metrics.At(1).Gauge().DataPoints()
		require.Equal(t, 1, doubleDPs.Len())
		require.InDelta(t, 4.20, doubleDPs.At(0).DoubleValue(), 0.001)
	})

	t.Run("float string coerced to int", func(t *testing.T) {
		fields := []*field{
			{FieldName: "count", Value: "7.9"},
		}
		sm := newTestScopeMetrics()
		appendSearchMetrics(now, sm, SearchConfig{
			Metrics: []MetricConfig{{MetricName: "m", ValueColumn: "count", ValueType: MetricValueTypeInt}},
		}, fields)

		dps := sm.Metrics().At(0).Gauge().DataPoints()
		require.Equal(t, 1, dps.Len())
		require.Equal(t, int64(7), dps.At(0).IntValue())
	})

	t.Run("unparseable value produces no data point", func(t *testing.T) {
		fields := []*field{
			{FieldName: "count", Value: "ayyy its batmanta time"},
		}
		sm := newTestScopeMetrics()
		appendSearchMetrics(now, sm, SearchConfig{
			Metrics: []MetricConfig{{MetricName: "m", ValueColumn: "count", ValueType: MetricValueTypeInt}},
		}, fields)

		dps := sm.Metrics().At(0).Gauge().DataPoints()
		require.Equal(t, 0, dps.Len())
	})

	t.Run("missing value column produces no data point", func(t *testing.T) {
		fields := []*field{
			{FieldName: "host", Value: "srv1"},
		}
		sm := newTestScopeMetrics()
		appendSearchMetrics(now, sm, SearchConfig{
			Metrics: []MetricConfig{{MetricName: "m", ValueColumn: "count", ValueType: MetricValueTypeInt}},
		}, fields)

		dps := sm.Metrics().At(0).Gauge().DataPoints()
		require.Equal(t, 0, dps.Len())
	})
}

func TestFormatSPLForSearch(t *testing.T) {
	tests := []struct {
		name               string
		spl                string
		earliest           string
		latest             string
		collectionInterval time.Duration
		expected           string
	}{
		{
			name:               "tstats adds collection interval time range before by",
			spl:                "| tstats count where index=_* by index",
			collectionInterval: 2 * time.Minute,
			expected:           "search=| tstats count where index=_* earliest=-2m latest=now by index",
		},
		{
			name:               "tstats with config earliest and latest",
			spl:                "| tstats count where index=_introspection by splunk_server",
			earliest:           "-10m",
			latest:             "now",
			collectionInterval: 2 * time.Minute,
			expected:           "search=| tstats count where index=_introspection earliest=-10m latest=now by splunk_server",
		},
		{
			name:               "tstats already has earliest adds latest",
			spl:                "| tstats count where index=_* earliest=-30m by index",
			collectionInterval: 2 * time.Minute,
			expected:           "search=| tstats count where index=_* earliest=-30m latest=now by index",
		},
		{
			name:               "tstats already has latest adds earliest",
			spl:                "| tstats count where index=_* latest=-10m by index",
			collectionInterval: 2 * time.Minute,
			expected:           "search=| tstats count where index=_* latest=-10m earliest=-2m by index",
		},
		{
			name:               "tstats already has both time modifiers unchanged",
			spl:                "| tstats count where index=_* earliest=-30m latest=-10m by index",
			collectionInterval: 2 * time.Minute,
			expected:           "search=| tstats count where index=_* earliest=-30m latest=-10m by index",
		},
		{
			name:               "tstats without by clause appends time range",
			spl:                "| tstats count where index=_*",
			collectionInterval: 2 * time.Minute,
			expected:           "search=| tstats count where index=_* earliest=-2m latest=now",
		},
		{
			name:               "search adds collection interval time range",
			spl:                "index=_internal | stats count by host",
			collectionInterval: 2 * time.Minute,
			expected:           "search=search earliest=-2m latest=now index=_internal | stats count by host",
		},
		{
			name:               "search config time range",
			spl:                "index=_internal | stats count",
			earliest:           "-1h",
			latest:             "-5m",
			collectionInterval: 2 * time.Minute,
			expected:           "search=search earliest=-1h latest=-5m index=_internal | stats count",
		},
		{
			name:               "spl has earliest, inject latest from default",
			spl:                "index=_internal earliest=-30m | stats count",
			collectionInterval: 2 * time.Minute,
			expected:           "search=search latest=now index=_internal earliest=-30m | stats count",
		},
		{
			name:               "both earliest and latest",
			spl:                "index=_internal earliest=-30m latest=-10m | stats count",
			collectionInterval: 2 * time.Minute,
			expected:           "search=search index=_internal earliest=-30m latest=-10m | stats count",
		},
		{
			name:               "has search command needs time range after",
			spl:                "search index=_internal | stats count",
			collectionInterval: 5 * time.Minute,
			expected:           "search=search earliest=-5m latest=now index=_internal | stats count",
		},
		{
			name:               "already fully formatted",
			spl:                "search=search index=_internal",
			collectionInterval: 2 * time.Minute,
			expected:           "search=search earliest=-2m latest=now index=_internal",
		},
		{
			name:               "rest command",
			spl:                "| rest /services/server/info",
			collectionInterval: 2 * time.Minute,
			expected:           "search=| rest /services/server/info",
		},
		{
			name:               "urlencoding needed",
			spl:                `index=_internal | eval x=(a + b) | eval y="100%" | eval z="a:b" | eval q="a^b" | eval r="a\b" | eval s="val" | eval t="a?b"`,
			collectionInterval: 2 * time.Minute,
			expected:           `search=search earliest=-2m latest=now index=_internal | eval x=(a + b) | eval y="100%" | eval z="a:b" | eval q="a^b" | eval r="a\b" | eval s="val" | eval t="a?b"`,
		},
		{
			name:               "collection interval in hours",
			spl:                "index=_internal | stats count",
			collectionInterval: 1 * time.Hour,
			expected:           "search=search earliest=-1h latest=now index=_internal | stats count",
		},
		{
			name:               "collection interval in seconds",
			spl:                "index=_internal | stats count",
			collectionInterval: 30 * time.Second,
			expected:           "search=search earliest=-30s latest=now index=_internal | stats count",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s := &splunkScraper{
				conf: &Config{
					ControllerConfig: scraperhelper.ControllerConfig{
						CollectionInterval: test.collectionInterval,
					},
				},
			}
			srch := SearchConfig{
				SPL:      test.spl,
				Earliest: test.earliest,
				Latest:   test.latest,
			}
			result := s.formatSPLForSearch(srch)
			decoded, err := url.QueryUnescape(result)
			require.NoError(t, err)
			require.Equal(t, test.expected, decoded)
		})
	}
}

func TestFormatSPLURLEncoding(t *testing.T) {
	s := &splunkScraper{
		conf: &Config{
			ControllerConfig: scraperhelper.ControllerConfig{
				CollectionInterval: 2 * time.Minute,
			},
		},
	}

	result := s.formatSPLForSearch(SearchConfig{
		SPL: `index=_internal | eval x=(a + b) | eval y="100%" | eval z="a:b" | eval q="a^b" | eval r="a\b" | eval s="val" | eval t="a?b"`,
	})

	for _, encoded := range []string{"%2B", "%3F", "%28", "%29", "%5E", "%5C", "%22", "%3A", "%25"} {
		require.Contains(t, result, encoded, "SPL must be URL-encoded before being sent to Splunk, missing %s", encoded)
	}
}

func TestFormatDurationForSplunk(t *testing.T) {
	tests := []struct {
		duration time.Duration
		expected string
	}{
		{2 * time.Minute, "2m"},
		{30 * time.Second, "30s"},
		{1 * time.Hour, "1h"},
		{90 * time.Minute, "1h30m"},
		{2*time.Minute + 30*time.Second, "2m30s"},
	}

	for _, test := range tests {
		t.Run(test.expected, func(t *testing.T) {
			result := formatDurationForSplunk(test.duration)
			require.Equal(t, test.expected, result)
		})
	}
}

// capturedTTLRequest is what the mock control endpoint observed, handed back over a channel so
// the test goroutine owns it exclusively rather than sharing it with the handler.
type capturedTTLRequest struct {
	method string
	path   string
	body   []byte
	err    error
}

// TestSetSearchJobTTLByID verifies that the control request sends the configured timeout
// as a whole number of seconds, as required by Splunk's setttl action.
func TestSetSearchJobTTLByID(t *testing.T) {
	const sid = "test-search-id"

	tests := []struct {
		desc     string
		timeout  time.Duration
		expected string
	}{
		{desc: "default timeout", timeout: 60 * time.Second, expected: "60"},
		{desc: "sub minute timeout", timeout: 11 * time.Second, expected: "11"},
		{desc: "multi minute timeout", timeout: 2 * time.Minute, expected: "120"},
	}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			// Buffered so the handler never blocks, and so a second unexpected request would be
			// visible as a surplus entry rather than deadlocking the test.
			captured := make(chan capturedTTLRequest, 1)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				captured <- capturedTTLRequest{method: r.Method, path: r.URL.Path, body: body, err: err}
				w.WriteHeader(http.StatusOK)
			}))
			defer ts.Close()

			cfg := createConfig(ts, false)
			cfg.ControllerConfig.Timeout = test.timeout

			host := &mockHost{
				extensions: map[component.ID]component.Component{
					component.MustNewIDWithName("basicauth", "client"): extensionauthtest.NewNopClient(),
				},
			}

			scraper := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			client, err := newSplunkEntClient(t.Context(), cfg, host, componenttest.NewNopTelemetrySettings())
			require.NoError(t, err)
			scraper.splunkClient = client

			require.NoError(t, scraper.setSearchJobTTLByID(sid))

			var got capturedTTLRequest
			require.Eventually(t, func() bool {
				select {
				case got = <-captured:
					return true
				default:
					return false
				}
			}, time.Second, 10*time.Millisecond, "control endpoint was never called")
			require.Empty(t, captured, "expected exactly one request to the control endpoint")

			require.NoError(t, got.err)
			// createAPIRequest builds a GET, which this call has to flip to POST.
			require.Equal(t, http.MethodPost, got.method)
			require.Equal(t, "/services/search/jobs/"+sid+"/control", got.path)

			form, err := url.ParseQuery(string(got.body))
			require.NoError(t, err)
			require.Equal(t, "setttl", form.Get("action"))
			require.Equal(t, test.expected, form.Get("ttl"))
		})
	}
}

// closeTrackingBody records whether Close was called and can fail reads.
type closeTrackingBody struct {
	io.ReadCloser
	closed  *atomic.Bool
	readErr error
}

func (b *closeTrackingBody) Read(p []byte) (int, error) {
	if b.readErr != nil {
		return 0, b.readErr
	}
	return b.ReadCloser.Read(p)
}

func (b *closeTrackingBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

// closeTrackingTransport wraps every response body so tests can tell
// whether the caller closed it.
type closeTrackingTransport struct {
	next    http.RoundTripper
	closed  atomic.Bool
	readErr error
}

func (t *closeTrackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &closeTrackingBody{ReadCloser: resp.Body, closed: &t.closed, readErr: t.readErr}
	return resp, nil
}

func TestSetSearchJobTTLByIDClosesResponseBody(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		readErr error
		wantErr bool
	}{
		{name: "success", status: http.StatusOK},
		{name: "non-200 status", status: http.StatusInternalServerError, wantErr: true},
		{name: "body read error", status: http.StatusInternalServerError, readErr: errors.New("read failed"), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte("response body"))
			}))
			defer ts.Close()

			cfg := createConfig(ts, false)
			host := &mockHost{
				extensions: map[component.ID]component.Component{
					component.MustNewIDWithName("basicauth", "client"): extensionauthtest.NewNopClient(),
				},
			}

			scraper := newSplunkMetricsScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			client, err := newSplunkEntClient(t.Context(), cfg, host, componenttest.NewNopTelemetrySettings())
			require.NoError(t, err)

			httpClient := client.clients[typeSh].client
			next := httpClient.Transport
			if next == nil {
				next = http.DefaultTransport
			}
			tracker := &closeTrackingTransport{next: next, readErr: tt.readErr}
			httpClient.Transport = tracker
			scraper.splunkClient = client

			err = scraper.setSearchJobTTLByID("test-sid")
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.True(t, tracker.closed.Load(), "response body must be closed")
		})
	}
}
