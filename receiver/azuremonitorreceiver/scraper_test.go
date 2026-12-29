// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azuremonitorreceiver"

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/monitor/armmonitor"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v4"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azuremonitorreceiver/internal/metadata"
)

func TestNewScraper(t *testing.T) {
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*Config)

	scraper := newScraper(cfg, receivertest.NewNopSettings(metadata.Type))
	require.Empty(t, scraper.resources)
}

func createDefaultTestConfig() *Config {
	cfg := createDefaultConfig().(*Config)
	cfg.TenantID = "fake-tenant-id"
	cfg.SubscriptionIDs = []string{"subscriptionId1", "subscriptionId3"}
	return cfg
}

func TestAzureScraperScrape(t *testing.T) {
	type fields struct {
		cfg *Config
	}
	type args struct {
		ctx context.Context
	}
	cfg := createDefaultTestConfig()
	cfg.MaximumNumberOfMetricsInACall = 2
	cfg.AppendTagsAsAttributes = []string{}
	cfg.SubscriptionIDs = []string{"subscriptionId1", "subscriptionId3"}

	cfgTagsEnabled := createDefaultTestConfig()
	cfgTagsEnabled.AppendTagsAsAttributes = []string{"*"}
	cfgTagsEnabled.MaximumNumberOfMetricsInACall = 2
	cfgTagsEnabled.SubscriptionIDs = []string{"subscriptionId1", "subscriptionId3"}

	cfgTagsSelective := createDefaultTestConfig()
	cfgTagsSelective.AppendTagsAsAttributes = []string{"tagName1"}
	cfgTagsSelective.MaximumNumberOfMetricsInACall = 2
	cfgTagsSelective.SubscriptionIDs = []string{"subscriptionId1", "subscriptionId3"}

	cfgSubNameAttr := createDefaultTestConfig()
	cfgSubNameAttr.AppendTagsAsAttributes = []string{}
	cfgSubNameAttr.SubscriptionIDs = []string{"subscriptionId1", "subscriptionId3"}
	cfgSubNameAttr.MetricsBuilderConfig.ResourceAttributes.AzuremonitorSubscription.Enabled = true

	cfgTagsCaseInsensitive := createDefaultTestConfig()
	cfgTagsCaseInsensitive.AppendTagsAsAttributes = []string{"TAGNAME1"}
	cfgTagsCaseInsensitive.MaximumNumberOfMetricsInACall = 2
	cfgTagsCaseInsensitive.SubscriptionIDs = []string{"subscriptionId1", "subscriptionId3"}

	tests := []struct {
		name    string
		fields  fields
		args    args
		wantErr bool
	}{
		{
			name: "metrics_golden",
			fields: fields{
				cfg: cfg,
			},
			args: args{
				ctx: t.Context(),
			},
		},
		{
			name: "metrics_tags_golden",
			fields: fields{
				cfg: cfgTagsEnabled,
			},
			args: args{
				ctx: t.Context(),
			},
		},
		{
			name: "metrics_selective_tags",
			fields: fields{
				cfg: cfgTagsSelective,
			},
			args: args{
				ctx: t.Context(),
			},
		},
		{
			name: "metrics_subname_golden",
			fields: fields{
				cfg: cfgSubNameAttr,
			},
			args: args{
				ctx: t.Context(),
			},
		},
		{
			name: "metrics_selective_tags",
			fields: fields{
				cfg: cfgTagsCaseInsensitive,
			},
			args: args{
				ctx: t.Context(),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := receivertest.NewNopSettings(metadata.Type)

			optionsResolver := newMockClientOptionsResolver(
				getSubscriptionByIDMockData(),
				getSubscriptionsMockData(),
				getResourcesMockData(),
				getMetricsDefinitionsMockData(),
				getMetricsValuesMockData(),
				nil,
			)

			s := &azureScraper{
				cfg:                          tt.fields.cfg,
				settings:                     settings.TelemetrySettings,
				mb:                           metadata.NewMetricsBuilder(tt.fields.cfg.MetricsBuilderConfig, settings),
				mutex:                        &sync.Mutex{},
				time:                         getTimeMock(),
				clientOptionsResolver:        optionsResolver,
				storageAccountSpecificConfig: newStorageAccountSpecificConfig(tt.fields.cfg.Services),

				// From there, initialize everything that is normally initialized in start() func
				subscriptions: map[string]*azureSubscription{},
				resources:     map[string]map[string]*azureResource{},
			}

			metrics, err := s.scrape(tt.args.ctx)
			if (err != nil) != tt.wantErr {
				t.Errorf("azureScraper.scrape() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			expectedFile := filepath.Join("testdata", "expected_metrics", tt.name+".yaml")
			expectedMetrics, err := golden.ReadMetrics(expectedFile)
			require.NoError(t, err)
			require.NoError(t, pmetrictest.CompareMetrics(
				expectedMetrics,
				metrics,
				pmetrictest.IgnoreTimestamp(),
				pmetrictest.IgnoreStartTimestamp(),
				pmetrictest.IgnoreMetricsOrder(),
				pmetrictest.IgnoreResourceMetricsOrder(),
			))
		})
	}
}

func TestAzureScraperScrape_ChronologicalAndNoDuplicate(t *testing.T) {
	fakeSubID := "subscriptionId1"
	resourceID := "/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1"
	metricName := "metric1"
	var unit armmonitor.MetricUnit = "unit1"
	value1 := 10.0
	value2 := 12.0

	collectionTime := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	t1 := collectionTime.Add(-2 * time.Hour)
	t2 := collectionTime.Add(-70 * time.Minute)

	mockMetricsValues1 := map[string]map[string]armmonitor.MetricsClientListResponse{
		resourceID: {
			metricName: armmonitor.MetricsClientListResponse{
				Response: armmonitor.Response{
					Value: []*armmonitor.Metric{
						{
							Name: &armmonitor.LocalizableString{Value: new(metricName)},
							Unit: &unit,
							Timeseries: []*armmonitor.TimeSeriesElement{
								{
									Data: []*armmonitor.MetricValue{
										{TimeStamp: &t1, Average: &value1},
										{TimeStamp: &t2, Average: &value2},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	optionsResolver1 := newMockClientOptionsResolver(
		getSubscriptionByIDMockData(),
		getSubscriptionsMockData(),
		getResourcesMockData(),
		getMetricsDefinitionsMockData(),
		mockMetricsValues1,
		nil,
	)

	observedCore, observedLogs := observer.New(zapcore.DebugLevel)
	settings := receivertest.NewNopSettings(metadata.Type)
	settings.Logger = zap.New(observedCore)
	cfg := createDefaultTestConfig()
	cfg.SubscriptionIDs = []string{fakeSubID}
	cfg.Metrics = NestedListAlias{
		"namespace1": {
			"metric1": {"Average"},
		},
	}

	s := &azureScraper{
		cfg:                          cfg,
		settings:                     settings.TelemetrySettings,
		mb:                           metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings),
		mutex:                        &sync.Mutex{},
		time:                         &timeMock{time: collectionTime},
		clientOptionsResolver:        optionsResolver1,
		storageAccountSpecificConfig: newStorageAccountSpecificConfig(cfg.Services),
		subscriptions:                map[string]*azureSubscription{},
		resources:                    map[string]map[string]*azureResource{},
	}

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, metrics.DataPointCount())

	rm := metrics.ResourceMetrics().At(0)
	sm := rm.ScopeMetrics().At(0)
	m := sm.Metrics().At(0)
	dps := m.Gauge().DataPoints()

	dp1 := dps.At(0)
	dp2 := dps.At(1)
	assert.Equal(t, value1, dp1.DoubleValue())
	assert.Equal(t, pcommon.NewTimestampFromTime(t1), dp1.Timestamp())
	assert.Equal(t, value2, dp2.DoubleValue())
	assert.Equal(t, pcommon.NewTimestampFromTime(t2), dp2.Timestamp())

	emittedLogs := observedLogs.FilterMessage("Emitting Azure Metric data point").All()
	require.Len(t, emittedLogs, 2)
	assert.Equal(t, map[string]any{
		"collection_time":      collectionTime,
		"data_point_delay":     2 * time.Hour,
		"data_point_timestamp": t1,
		"metric_name":          metricName,
		"resource_id":          resourceID,
	}, emittedLogs[0].ContextMap())
	assert.Equal(t, map[string]any{
		"collection_time":      collectionTime,
		"data_point_delay":     70 * time.Minute,
		"data_point_timestamp": t2,
		"metric_name":          metricName,
		"resource_id":          resourceID,
	}, emittedLogs[1].ContextMap())

	t3 := collectionTime
	value3 := 15.0
	mockMetricsValues2 := map[string]map[string]armmonitor.MetricsClientListResponse{
		resourceID: {
			metricName: armmonitor.MetricsClientListResponse{
				Response: armmonitor.Response{
					Value: []*armmonitor.Metric{
						{
							Name: &armmonitor.LocalizableString{Value: new(metricName)},
							Unit: &unit,
							Timeseries: []*armmonitor.TimeSeriesElement{
								{
									Data: []*armmonitor.MetricValue{
										{TimeStamp: &t1, Average: &value1},
										{TimeStamp: &t2, Average: &value2},
										{TimeStamp: &t3, Average: &value3},
									},
								},
							},
						},
					},
				},
			},
		},
	}

	s.clientOptionsResolver = newMockClientOptionsResolver(
		getSubscriptionByIDMockData(),
		getSubscriptionsMockData(),
		getResourcesMockData(),
		getMetricsDefinitionsMockData(),
		mockMetricsValues2,
		nil,
	)

	mockTime := s.time.(*timeMock)
	mockTime.time = mockTime.time.Add(time.Minute)

	s.mb = metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings)

	metrics2, err := s.scrape(t.Context())
	require.NoError(t, err)

	require.Equal(t, 1, metrics2.DataPointCount())
	dp3 := metrics2.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	assert.Equal(t, value3, dp3.DoubleValue())
	assert.Equal(t, pcommon.NewTimestampFromTime(t3), dp3.Timestamp())
}

// Azure returns timestamps that have no value yet for metrics that are published with a delay.
// Such empty timestamps must not be recorded as emitted, otherwise their value is skipped
// once it becomes available.
func TestAzureScraperScrape_DelayedValueIsEmitted(t *testing.T) {
	fakeSubID := "subscriptionId1"
	resourceID := "/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1"
	metricName := "metric1"
	var unit armmonitor.MetricUnit = "unit1"
	value1 := 10.0
	value2 := 12.0

	collectionTime := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	t1 := collectionTime.Add(-10 * time.Minute)
	t2 := collectionTime.Add(-5 * time.Minute)

	newMockMetricsValues := func(data ...*armmonitor.MetricValue) map[string]map[string]armmonitor.MetricsClientListResponse {
		return map[string]map[string]armmonitor.MetricsClientListResponse{
			resourceID: {
				metricName: armmonitor.MetricsClientListResponse{
					Response: armmonitor.Response{
						Value: []*armmonitor.Metric{
							{
								Name:       &armmonitor.LocalizableString{Value: new(metricName)},
								Unit:       &unit,
								Timeseries: []*armmonitor.TimeSeriesElement{{Data: data}},
							},
						},
					},
				},
			},
		}
	}
	newOptionsResolver := func(data ...*armmonitor.MetricValue) ClientOptionsResolver {
		return newMockClientOptionsResolver(
			getSubscriptionByIDMockData(),
			getSubscriptionsMockData(),
			getResourcesMockData(),
			getMetricsDefinitionsMockData(),
			newMockMetricsValues(data...),
			nil,
		)
	}

	settings := receivertest.NewNopSettings(metadata.Type)
	cfg := createDefaultTestConfig()
	cfg.SubscriptionIDs = []string{fakeSubID}
	cfg.Metrics = NestedListAlias{
		"namespace1": {
			"metric1": {"Average"},
		},
	}

	// First scrape: the value of t2 is not published yet.
	s := &azureScraper{
		cfg:                          cfg,
		settings:                     settings.TelemetrySettings,
		mb:                           metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings),
		mutex:                        &sync.Mutex{},
		time:                         &timeMock{time: collectionTime},
		clientOptionsResolver:        newOptionsResolver(&armmonitor.MetricValue{TimeStamp: &t1, Average: &value1}, &armmonitor.MetricValue{TimeStamp: &t2}),
		storageAccountSpecificConfig: newStorageAccountSpecificConfig(cfg.Services),
		subscriptions:                map[string]*azureSubscription{},
		resources:                    map[string]map[string]*azureResource{},
	}

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics.DataPointCount())
	dp1 := metrics.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	assert.Equal(t, value1, dp1.DoubleValue())
	assert.Equal(t, pcommon.NewTimestampFromTime(t1), dp1.Timestamp())

	// Second scrape: the value of t2 is now published.
	s.clientOptionsResolver = newOptionsResolver(&armmonitor.MetricValue{TimeStamp: &t1, Average: &value1}, &armmonitor.MetricValue{TimeStamp: &t2, Average: &value2})
	mockTime := s.time.(*timeMock)
	mockTime.time = mockTime.time.Add(time.Minute)
	s.mb = metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings)

	metrics2, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, metrics2.DataPointCount())
	dp2 := metrics2.ResourceMetrics().At(0).ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0)
	assert.Equal(t, value2, dp2.DoubleValue())
	assert.Equal(t, pcommon.NewTimestampFromTime(t2), dp2.Timestamp())
}

// Refreshing the metrics definitions cache must not emit again the values that were already emitted.
func TestAzureScraperScrape_NoDuplicateAfterDefinitionsRefresh(t *testing.T) {
	fakeSubID := "subscriptionId1"
	resourceID := "/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1"
	metricName := "metric1"
	var unit armmonitor.MetricUnit = "unit1"
	value1 := 10.0
	value2 := 12.0

	collectionTime := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	t1 := collectionTime.Add(-10 * time.Minute)
	t2 := collectionTime.Add(-5 * time.Minute)

	mockMetricsValues := map[string]map[string]armmonitor.MetricsClientListResponse{
		resourceID: {
			metricName: armmonitor.MetricsClientListResponse{
				Response: armmonitor.Response{
					Value: []*armmonitor.Metric{
						{
							Name: &armmonitor.LocalizableString{Value: new(metricName)},
							Unit: &unit,
							Timeseries: []*armmonitor.TimeSeriesElement{{Data: []*armmonitor.MetricValue{
								{TimeStamp: &t1, Average: &value1},
								{TimeStamp: &t2, Average: &value2},
							}}},
						},
					},
				},
			},
		},
	}

	settings := receivertest.NewNopSettings(metadata.Type)
	cfg := createDefaultTestConfig()
	cfg.SubscriptionIDs = []string{fakeSubID}
	cfg.Metrics = NestedListAlias{
		"namespace1": {
			"metric1": {"Average"},
		},
	}
	// Refresh the metrics definitions on every scrape.
	cfg.CacheResourcesDefinitions = 0

	s := &azureScraper{
		cfg:      cfg,
		settings: settings.TelemetrySettings,
		mb:       metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings),
		mutex:    &sync.Mutex{},
		time:     &timeMock{time: collectionTime},
		clientOptionsResolver: newMockClientOptionsResolver(
			getSubscriptionByIDMockData(),
			getSubscriptionsMockData(),
			getResourcesMockData(),
			getMetricsDefinitionsMockData(),
			mockMetricsValues,
			nil,
		),
		storageAccountSpecificConfig: newStorageAccountSpecificConfig(cfg.Services),
		subscriptions:                map[string]*azureSubscription{},
		resources:                    map[string]map[string]*azureResource{},
	}

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, metrics.DataPointCount())

	// Azure returns the same values, which are still in the queried time range.
	mockTime := s.time.(*timeMock)
	mockTime.time = mockTime.time.Add(time.Minute)
	s.mb = metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings)

	metrics2, err := s.scrape(t.Context())
	require.NoError(t, err)
	require.Equal(t, 0, metrics2.DataPointCount(), "values already emitted must not be emitted again after a definitions refresh")
}

func TestAzureScraperScrapeFilterMetrics(t *testing.T) {
	fakeSubID := "azuremonitor-receiver"
	metricNamespace1, metricNamespace2 := "Microsoft.ServiceA/namespace1", "Microsoft.ServiceB/namespace2"
	metricName1, metricName2, metricName3 := "ConnectionsTotal", "IncomingMessages", "TransferredBytes"
	metricAggregation1, metricAggregation2, metricAggregation3 := "Count", "Maximum", "Minimum"
	cfgLimitedMertics := createDefaultTestConfig()
	cfgLimitedMertics.SubscriptionIDs = []string{fakeSubID}
	cfgLimitedMertics.Metrics = NestedListAlias{
		metricNamespace1: {
			metricName1: {metricAggregation1},
		},
		metricNamespace2: {
			metricName2: {filterAllAggregations},
			metricName3: {metricAggregation2, metricAggregation3},
		},
	}

	t.Run("should filter metrics and aggregations", func(t *testing.T) {
		name := "resource-name"
		id1 := "/subscription/" + fakeSubID + "/resourceGroups/resource-group/providers/" + metricNamespace1 + "/" + name
		id2 := "/subscription/" + fakeSubID + "/resourceGroups/resource-group/providers/" + metricNamespace2 + "/" + name
		location := "location-name"
		timeGrain := "PT1M"
		var unit armmonitor.MetricUnit = "u"
		var valueCount float64 = 11
		valueMaximum := 123.45
		valueMinimum := 0.1

		subscriptionsByIDMockData := newSubscriptionsByIDMockData(map[string]string{
			fakeSubID: "displayname",
		})
		resourceMockData := newResourcesMockData(map[string][][]*armresources.GenericResourceExpanded{
			fakeSubID: {
				{{ID: &id1, Location: &location, Name: &name, Type: &metricNamespace1}},
				{{ID: &id2, Location: &location, Name: &name, Type: &metricNamespace2}},
			},
		})

		metricsDefinitionMockData := newMetricsDefinitionMockData(map[string][]metricsDefinitionMockInput{
			id1: {
				{namespace: metricNamespace1, name: metricName1, timeGrain: timeGrain},
			},
			id2: {
				{namespace: metricNamespace2, name: metricName2, timeGrain: timeGrain},
				{namespace: metricNamespace2, name: metricName3, timeGrain: timeGrain},
			},
		})

		metricsMockData := newMetricsClientListResponseMockData(map[string]map[string][]metricsClientListResponseMockInput{
			id1: {
				metricName1: {{
					Name: metricName1,
					Unit: unit,
					TimeSeries: []*armmonitor.TimeSeriesElement{{Data: []*armmonitor.MetricValue{
						{Count: &valueCount},
					}}},
				}},
			},
			id2: {
				metricName2: {{
					Name: metricName2,
					Unit: unit,
					TimeSeries: []*armmonitor.TimeSeriesElement{{Data: []*armmonitor.MetricValue{
						{Average: &valueMaximum, Count: &valueCount, Maximum: &valueMaximum, Minimum: &valueMinimum, Total: &valueCount},
					}}},
				}},
				metricName3: {{
					Name: metricName3,
					Unit: unit,
					TimeSeries: []*armmonitor.TimeSeriesElement{{Data: []*armmonitor.MetricValue{
						{Maximum: &valueMaximum, Minimum: &valueMinimum},
					}}},
				}},
			},
		})

		optionsResolver := newMockClientOptionsResolver(
			subscriptionsByIDMockData,
			getSubscriptionsMockData(),
			resourceMockData,
			metricsDefinitionMockData,
			metricsMockData,
			nil,
		)

		settings := receivertest.NewNopSettings(metadata.Type)
		s := &azureScraper{
			cfg:                          cfgLimitedMertics,
			settings:                     settings.TelemetrySettings,
			mb:                           metadata.NewMetricsBuilder(metadata.DefaultMetricsBuilderConfig(), settings),
			mutex:                        &sync.Mutex{},
			time:                         getTimeMock(),
			clientOptionsResolver:        optionsResolver,
			storageAccountSpecificConfig: newStorageAccountSpecificConfig(cfgLimitedMertics.Services),

			// From there, initialize everything that is normally initialized in start() func
			subscriptions: map[string]*azureSubscription{},
			resources:     map[string]map[string]*azureResource{},
		}

		metrics, err := s.scrape(t.Context())

		require.NoError(t, err)
		expectedFile := filepath.Join("testdata", "expected_metrics", "metrics_filtered.yaml")
		expectedMetrics, err := golden.ReadMetrics(expectedFile)
		require.NoError(t, err)
		require.NoError(t, pmetrictest.CompareMetrics(
			expectedMetrics,
			metrics,
			pmetrictest.IgnoreTimestamp(),
			pmetrictest.IgnoreStartTimestamp(),
			pmetrictest.IgnoreMetricsOrder(),
			pmetrictest.IgnoreResourceMetricsOrder(),
		))
	})
}

// TestAzureScraperScrapeCustomNamespaceMetrics verifies that the scraper discovers and
// collects metrics from custom metric namespaces (e.g. "azure.vm.linux.guestmetrics"
// published by Azure Monitor Agent / MetricsExtension). The Azure Monitor
// MetricDefinitions API only returns such metrics when the metricnamespace query
// parameter is explicitly provided; without it only platform metrics are returned.
func TestAzureScraperScrapeCustomNamespaceMetrics(t *testing.T) {
	fakeSubID := "sub-id-1"
	vmType := "Microsoft.Compute/virtualMachines"
	customNamespace := "azure.vm.linux.guestmetrics"
	metricName := "disk/free_percent"
	timeGrain := "PT1M"
	var unit armmonitor.MetricUnit = "Percent"
	diskFreePercent := 92.5

	cfg := createDefaultTestConfig()
	cfg.SubscriptionIDs = []string{fakeSubID}
	cfg.Services = []string{vmType}
	cfg.Metrics = NestedListAlias{
		customNamespace: {
			metricName: {"Average"},
		},
	}

	vmName := "my-vm"
	vmID := "/subscriptions/" + fakeSubID + "/resourceGroups/rg/providers/" + vmType + "/" + vmName
	location := "eastus"

	subscriptionsByIDMockData := newSubscriptionsByIDMockData(map[string]string{
		fakeSubID: "My Subscription",
	})
	resourceMockData := newResourcesMockData(map[string][][]*armresources.GenericResourceExpanded{
		fakeSubID: {
			{{ID: &vmID, Location: &location, Name: &vmName, Type: &vmType}},
		},
	})

	// The default (nil) MetricDefinitions call returns nothing for this resource.
	// The namespace-filtered call for "azure.vm.linux.guestmetrics" returns disk/free_percent.
	// The mock key "vmID::namespace" triggers the namespace-filtered mock path.
	metricsDefinitionMockData := newMetricsDefinitionMockData(map[string][]metricsDefinitionMockInput{
		vmID + "::" + customNamespace: {
			{namespace: customNamespace, name: metricName, timeGrain: timeGrain},
		},
	})

	metricsMockData := newMetricsClientListResponseMockData(map[string]map[string][]metricsClientListResponseMockInput{
		vmID: {
			metricName: {{
				Name: metricName,
				Unit: unit,
				TimeSeries: []*armmonitor.TimeSeriesElement{{Data: []*armmonitor.MetricValue{
					{Average: &diskFreePercent},
				}}},
			}},
		},
	})

	optionsResolver := newMockClientOptionsResolver(
		subscriptionsByIDMockData,
		getSubscriptionsMockData(),
		resourceMockData,
		metricsDefinitionMockData,
		metricsMockData,
		nil,
	)

	settings := receivertest.NewNopSettings(metadata.Type)
	s := &azureScraper{
		cfg:                          cfg,
		settings:                     settings.TelemetrySettings,
		mb:                           metadata.NewMetricsBuilder(metadata.DefaultMetricsBuilderConfig(), settings),
		mutex:                        &sync.Mutex{},
		time:                         getTimeMock(),
		clientOptionsResolver:        optionsResolver,
		storageAccountSpecificConfig: newStorageAccountSpecificConfig(cfg.Services),
		subscriptions:                map[string]*azureSubscription{},
		resources:                    map[string]map[string]*azureResource{},
	}

	metrics, err := s.scrape(t.Context())
	require.NoError(t, err)
	expectedFile := filepath.Join("testdata", "expected_metrics", "metrics_custom_namespace.yaml")
	expectedMetrics, err := golden.ReadMetrics(expectedFile)
	require.NoError(t, err)
	require.NoError(t, pmetrictest.CompareMetrics(
		expectedMetrics,
		metrics,
		pmetrictest.IgnoreTimestamp(),
		pmetrictest.IgnoreStartTimestamp(),
		pmetrictest.IgnoreMetricsOrder(),
		pmetrictest.IgnoreResourceMetricsOrder(),
	))
}

func getSubscriptionByIDMockData() map[string]armsubscriptions.ClientGetResponse {
	return newSubscriptionsByIDMockData(map[string]string{
		"subscriptionId1": "subscriptionDisplayName1",
		"subscriptionId2": "subscriptionDisplayName2",
		"subscriptionId3": "subscriptionDisplayName3",
	})
}

func getSubscriptionsMockData() []armsubscriptions.ClientListResponse {
	return newSubscriptionsListMockData([][]string{
		{"subscriptionId1", "subscriptionId2"},
		{"subscriptionId3"},
	})
}

func getNominalTestScraper() *azureScraper {
	optionsResolver := newMockClientOptionsResolver(
		getSubscriptionByIDMockData(),
		getSubscriptionsMockData(),
		getResourcesMockData(),
		getMetricsDefinitionsMockData(),
		getMetricsValuesMockData(),
		nil,
	)

	settings := receivertest.NewNopSettings(metadata.Type)
	cfg := createDefaultTestConfig()

	return &azureScraper{
		cfg:                          cfg,
		settings:                     settings.TelemetrySettings,
		mb:                           metadata.NewMetricsBuilder(metadata.DefaultMetricsBuilderConfig(), settings),
		mutex:                        &sync.Mutex{},
		time:                         getTimeMock(),
		clientOptionsResolver:        optionsResolver,
		storageAccountSpecificConfig: newStorageAccountSpecificConfig(cfg.Services),

		// From there, initialize everything that is normally initialized in start() func
		subscriptions: map[string]*azureSubscription{},
		resources:     map[string]map[string]*azureResource{},
	}
}

func TestAzureScraperGetResources(t *testing.T) {
	s := getNominalTestScraper()
	s.resources["subscriptionId1"] = map[string]*azureResource{}
	s.subscriptions["subscriptionId1"] = &azureSubscription{}
	s.cfg.CacheResources = 0
	s.loadResources(t.Context(), "subscriptionId1")
	assert.Contains(t, s.resources, "subscriptionId1")
	assert.Len(t, s.resources["subscriptionId1"], 3)

	s.clientOptionsResolver = newMockClientOptionsResolver(
		getSubscriptionByIDMockData(),
		getSubscriptionsMockData(),
		map[string][]armresources.ClientListResponse{
			"subscriptionId1": {{
				ResourceListResult: armresources.ResourceListResult{
					Value: nil, // Simulate resources disappear
				},
			}},
		},
		getMetricsDefinitionsMockData(),
		getMetricsValuesMockData(),
		nil,
	)
	s.loadResources(t.Context(), "subscriptionId1")
	assert.Contains(t, s.resources, "subscriptionId1")
	assert.Empty(t, s.resources["subscriptionId1"])
}

func TestAzureScraperGetResourcesWithTags(t *testing.T) {
	s := getNominalTestScraper()
	s.resources["subscriptionId1"] = map[string]*azureResource{}
	s.subscriptions["subscriptionId1"] = &azureSubscription{}
	s.cfg.CacheResources = 0

	tagValue := "tagValue1"
	s.cfg.ResourceTags = []ResourceTagFilter{
		{
			Name:  "tagName1",
			Value: &tagValue,
		},
	}

	s.loadResources(t.Context(), "subscriptionId1")

	assert.Len(t, s.resources["subscriptionId1"], 1)
	assert.Contains(t, s.resources["subscriptionId1"], "/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1")
}

func TestAzureScraperGetResourcesWithTagName(t *testing.T) {
	s := getNominalTestScraper()
	s.resources["subscriptionId1"] = map[string]*azureResource{}
	s.subscriptions["subscriptionId1"] = &azureSubscription{}
	s.cfg.CacheResources = 0

	s.cfg.ResourceTags = []ResourceTagFilter{
		{
			Name: "tagName1",
		},
	}

	s.loadResources(t.Context(), "subscriptionId1")

	assert.Len(t, s.resources["subscriptionId1"], 1)
	assert.Contains(t, s.resources["subscriptionId1"], "/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1")
}

func TestAzureScraperProcessResources(t *testing.T) {
	cfgWithSubTypes := createDefaultTestConfig()
	cfgWithoutSubTypes := createDefaultTestConfig()
	cfgWithoutSubTypes.Services = []string{}

	tests := []struct {
		name         string
		cfg          *Config
		resourcesArg []*armresources.GenericResourceExpanded
		expected     []*armresources.GenericResourceExpanded
	}{
		{
			name: "user selected sub types (blobServices etc)",
			cfg:  cfgWithSubTypes,
			resourcesArg: []*armresources.GenericResourceExpanded{
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1"),
					Type: new("Microsoft.Storage/storageAccounts"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Compute/virtualMachines/name1"),
					Type: new("Microsoft.Compute/virtualMachines"),
					Tags: map[string]*string{
						"tagB": new("tagB value"),
					},
				},
			},
			expected: []*armresources.GenericResourceExpanded{
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1"),
					Type: new("Microsoft.Storage/storageAccounts"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1/blobServices/default"),
					Type: new("Microsoft.Storage/storageAccounts/blobServices"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1/fileServices/default"),
					Type: new("Microsoft.Storage/storageAccounts/fileServices"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1/queueServices/default"),
					Type: new("Microsoft.Storage/storageAccounts/queueServices"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1/tableServices/default"),
					Type: new("Microsoft.Storage/storageAccounts/tableServices"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Compute/virtualMachines/name1"),
					Type: new("Microsoft.Compute/virtualMachines"),
					Tags: map[string]*string{
						"tagB": new("tagB value"),
					},
				},
			},
		},
		{
			name: "user didn't select sub type (blobServices etc)",
			cfg:  cfgWithoutSubTypes,
			resourcesArg: []*armresources.GenericResourceExpanded{
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1"),
					Type: new("Microsoft.Storage/storageAccounts"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Compute/virtualMachines/name1"),
					Type: new("Microsoft.Compute/virtualMachines"),
					Tags: map[string]*string{
						"tagB": new("tagB value"),
					},
				},
			},
			expected: []*armresources.GenericResourceExpanded{
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Storage/storageAccounts/name1"),
					Type: new("Microsoft.Storage/storageAccounts"),
					Tags: map[string]*string{
						"tagA": new("tagA value"),
					},
				},
				{
					ID:   new("/subscriptions/sub1/resourceGroups/rg1/providers/Microsoft.Compute/virtualMachines/name1"),
					Type: new("Microsoft.Compute/virtualMachines"),
					Tags: map[string]*string{
						"tagB": new("tagB value"),
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			optionsResolver := newMockClientOptionsResolver(
				getSubscriptionByIDMockData(),
				getSubscriptionsMockData(),
				getResourcesMockData(),
				getMetricsDefinitionsMockData(),
				getMetricsValuesMockData(),
				nil,
			)

			settings := receivertest.NewNopSettings(metadata.Type)

			s := &azureScraper{
				cfg:                          tt.cfg,
				settings:                     settings.TelemetrySettings,
				mb:                           metadata.NewMetricsBuilder(metadata.DefaultMetricsBuilderConfig(), settings),
				mutex:                        &sync.Mutex{},
				time:                         getTimeMock(),
				clientOptionsResolver:        optionsResolver,
				storageAccountSpecificConfig: newStorageAccountSpecificConfig(tt.cfg.Services),

				// From there, initialize everything that is normally initialized in start() func
				subscriptions: map[string]*azureSubscription{},
				resources:     map[string]map[string]*azureResource{},
			}

			assert.Equal(t, tt.expected, s.processResources(tt.resourcesArg))
		})
	}
}

func TestAzureScraperScrapeHonorTimeGrain(t *testing.T) {
	ctx := t.Context()

	t.Run("do_not_fetch_in_same_interval", func(t *testing.T) {
		s := getNominalTestScraper()

		metrics, err := s.scrape(ctx)

		require.NoError(t, err, "should not fail")
		require.Positive(t, metrics.MetricCount(), "should return metrics on first call")

		metrics, err = s.scrape(ctx)

		require.NoError(t, err, "should not fail")
		require.Equal(t, 0, metrics.MetricCount(), "should not return metrics on second call")
	})

	t.Run("fetch_each_new_interval", func(t *testing.T) {
		timeJitter := time.Second
		timeInterval := 50 * time.Second
		timeIntervals := []time.Time{
			time.Now().Add(time.Minute),
			time.Now().Add(time.Minute + 1*timeInterval - timeJitter),
			time.Now().Add(time.Minute + 2*timeInterval + timeJitter),
			time.Now().Add(time.Minute + 3*timeInterval - timeJitter),
			time.Now().Add(time.Minute + 4*timeInterval + timeJitter),
		}
		s := getNominalTestScraper()
		mockedTime := s.time.(*timeMock)

		for _, timeNowNew := range timeIntervals {
			// implementation uses time.Sub to check if timeWrapper.Now satisfy time grain
			// we can travel in time by adjusting result of timeWrapper.Now
			prevTime := mockedTime.time
			mockedTime.time = timeNowNew
			// Clear point-level deduplication so it doesn't interfere with the block-level guard test
			for _, subMap := range s.resources {
				for _, res := range subMap {
					for _, met := range res.metricsByCompositeKey {
						met.lastEmittedTimestamps = make(map[string]time.Time)
					}
				}
			}

			metrics, err := s.scrape(ctx)

			require.NoError(t, err, "should not fail")
			if prevTime.Minute() == timeNowNew.Minute() {
				require.Equal(t, 0, metrics.MetricCount(), "should not fetch metrics in the same minute")
			} else {
				require.Positive(t, metrics.MetricCount(), "should fetch metrics in a new minute")
			}
		}
	})
}

func getTimeMock() timeNowIface {
	return &timeMock{time: time.Now()}
}

func getResourcesMockData() map[string][]armresources.ClientListResponse {
	id1, id2, id3, id4,
		location1, name1, type1 := "/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1",
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId2",
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId3",
		"/subscriptions/subscriptionId3/resourceGroups/group1/resourceId1",
		"location1", "name1", "type1"

	tagName1, tagValue1 := "tagName1", "tagValue1"
	tagName2, tagValue2 := "tagName2", "tagValue2"

	return newResourcesMockData(map[string][][]*armresources.GenericResourceExpanded{
		"subscriptionId1": {
			{
				{
					ID: &id1, Location: &location1, Name: &name1, Type: &type1,
					Tags: map[string]*string{
						tagName1: &tagValue1,
						tagName2: &tagValue2,
					},
				},
				{
					ID: &id2, Location: &location1, Name: &name1, Type: &type1,
				},
			},
			{
				{
					ID: &id3, Location: &location1, Name: &name1, Type: &type1,
				},
			},
		},
		"subscriptionId3": {
			{
				{
					ID: &id4, Location: &location1, Name: &name1, Type: &type1,
				},
			},
		},
	})
}

func getMetricsDefinitionsMockData() map[string][]armmonitor.MetricDefinitionsClientListResponse {
	namespace1, namespace2, name1, name2, name3, name4, name5, name6, name7, timeGrain1, timeGrain2, dimension1, dimension2 := "namespace1",
		"namespace2", "metric1", "metric2", "metric3", "metric4", "metric5", "metric6", "metric7", "PT1M", "PT1H", "dimension1", "dimension2"

	return newMetricsDefinitionMockData(map[string][]metricsDefinitionMockInput{
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1": {
			{namespace: namespace1, name: name1, timeGrain: timeGrain1},
			{namespace: namespace1, name: name2, timeGrain: timeGrain1},
			{namespace: namespace1, name: name3, timeGrain: timeGrain1},
		},
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId2": {
			{namespace: namespace1, name: name4, timeGrain: timeGrain1},
			{namespace: namespace1, name: name5, timeGrain: timeGrain2, dimensions: []string{dimension1, dimension2}},
			{namespace: namespace1, name: name6, timeGrain: timeGrain2, dimensions: []string{dimension1}},
		},
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId3": {
			{namespace: namespace2, name: name7, timeGrain: timeGrain1},
		},
		"/subscriptions/subscriptionId3/resourceGroups/group1/resourceId1": {
			{namespace: namespace2, name: name7, timeGrain: timeGrain1},
		},
	})
}

func getMetricsValuesMockData() map[string]map[string]armmonitor.MetricsClientListResponse {
	name1, name2, name3, name4, name5, name6, name7, dimension1, dimension2, dimensionValue := "metric1", "metric2",
		"metric3", "metric4", "metric5", "metric6", "metric7", "dimension1", "dimension2", "dimension value"
	var unit1 armmonitor.MetricUnit = "unit1"
	var value1 float64 = 1

	return newMetricsClientListResponseMockData(map[string]map[string][]metricsClientListResponseMockInput{
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId1": {
			name1 + "," + name2: {
				{
					Name: name1, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Average: &value1, Count: &value1, Maximum: &value1, Minimum: &value1, Total: &value1},
						},
					}},
				},
				{
					Name: name2, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Average: &value1, Count: &value1, Maximum: &value1, Minimum: &value1, Total: &value1},
						},
					}},
				},
			},
			name3: {
				{
					Name: name3, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Average: &value1, Count: &value1, Maximum: &value1, Minimum: &value1, Total: &value1},
						},
					}},
				},
			},
		},
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId2": {
			name4: {
				{
					Name: name4, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Average: &value1, Count: &value1, Maximum: &value1, Minimum: &value1, Total: &value1},
						},
					}},
				},
			},
			name5: {
				{
					Name: name5, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Average: &value1, Count: &value1, Maximum: &value1, Minimum: &value1, Total: &value1},
						},
						Metadatavalues: []*armmonitor.MetadataValue{
							{Name: &armmonitor.LocalizableString{Value: &dimension1}, Value: &dimensionValue},
							{Name: &armmonitor.LocalizableString{Value: &dimension2}, Value: &dimensionValue},
						},
					}},
				},
			},
			name6: {
				{
					Name: name6, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Average: &value1, Count: &value1, Maximum: &value1, Minimum: &value1, Total: &value1},
						},
						Metadatavalues: []*armmonitor.MetadataValue{
							{Name: &armmonitor.LocalizableString{Value: &dimension1}, Value: &dimensionValue},
						},
					}},
				},
			},
		},
		"/subscriptions/subscriptionId1/resourceGroups/group1/resourceId3": {
			name7: {
				{
					Name: name7, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Count: &value1},
						},
						Metadatavalues: []*armmonitor.MetadataValue{
							{Name: &armmonitor.LocalizableString{Value: &dimension1}, Value: &dimensionValue},
						},
					}},
				},
			},
		},
		"/subscriptions/subscriptionId3/resourceGroups/group1/resourceId1": {
			name7: {
				{
					Name: name7, Unit: unit1,
					TimeSeries: []*armmonitor.TimeSeriesElement{{
						Data: []*armmonitor.MetricValue{
							{Count: &value1},
						},
						Metadatavalues: []*armmonitor.MetadataValue{
							{Name: &armmonitor.LocalizableString{Value: &dimension1}, Value: &dimensionValue},
						},
					}},
				},
			},
		},
	})
}

func TestGetMetricAggregations(t *testing.T) {
	testNamespaceName := "Microsoft.AAD/DomainServices"
	testMetricName := "MetricName"
	tests := []struct {
		name                  string
		filters               NestedListAlias
		supportedAggregations []string
		want                  []string
	}{
		{
			name:                  "should return supported aggregations when metrics filter empty",
			filters:               NestedListAlias{},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should return all aggregations when namespace not in filters",
			filters: NestedListAlias{
				"another.namespace": nil,
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should return all aggregations when metric in filters",
			filters: NestedListAlias{
				testNamespaceName: {
					testMetricName: {},
				},
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should return all aggregations ignoring metric name case",
			filters: NestedListAlias{
				testNamespaceName: {
					strings.ToLower(testMetricName): {},
				},
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should return all aggregations when asterisk in filters",
			filters: NestedListAlias{
				testNamespaceName: {
					testMetricName: {filterAllAggregations},
				},
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should be empty when metric not in filters",
			filters: NestedListAlias{
				testNamespaceName: {
					"not_this_metric": {},
				},
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{},
		},
		{
			name: "should return one aggregations",
			filters: NestedListAlias{
				testNamespaceName: {
					testMetricName: {aggregations[0]},
				},
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should return one aggregations ignoring aggregation case",
			filters: NestedListAlias{
				testNamespaceName: {
					testMetricName: {strings.ToLower(aggregations[0])},
				},
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should return one aggregations even if not supported",
			filters: NestedListAlias{
				testNamespaceName: {
					testMetricName: {aggregations[0]},
				},
			},
			supportedAggregations: []string{aggregations[2]},
			want:                  []string{aggregations[0]},
		},
		{
			name: "should return many aggregations",
			filters: NestedListAlias{
				testNamespaceName: {
					testMetricName: {aggregations[0], aggregations[2]},
				},
			},
			supportedAggregations: []string{aggregations[0]},
			want:                  []string{aggregations[0], aggregations[2]},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getMetricAggregations(testNamespaceName, testMetricName, tt.filters, tt.supportedAggregations)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestMapFindInsensitive(t *testing.T) {
	testNamespace := "Microsoft.AAD/DomainServices"
	testStr := "should be fine"
	testFilters := map[string]string{
		"microsoft.insights/components": "text",
		testNamespace:                   testStr,
	}
	tests := []struct {
		name string
		key  string
		want bool
	}{
		{
			name: "should find when same case",
			key:  testNamespace,
			want: true,
		},
		{
			name: "should find when different case",
			key:  strings.ToLower(testNamespace),
			want: true,
		},
		{
			name: "should not find when not exists",
			key:  "microsoft.eventhub/namespaces",
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := mapFindInsensitive(testFilters, tt.key)
			require.Equal(t, tt.want, ok)
			if ok {
				require.Equal(t, testStr, got)
			}
		})
	}
}

func TestBuildSubTypeResource_PointersAreDistinct(t *testing.T) {
	orig := armresources.GenericResourceExpanded{
		ID:       new("/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/myResource"),
		Type:     new("Microsoft.Storage/storageAccounts"),
		Name:     new("myResource"),
		Location: new("westeurope"),
		Tags: map[string]*string{
			"env": new("prod"),
		},
	}

	newType := "Microsoft.Storage/storageAccounts/blobServices"
	newID := "/subscriptions/sub/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/myResource/blobServices/default"
	cloned := buildSubTypeResource(orig, newType, newID)

	require.NotNil(t, cloned)
	require.NotEqual(t, orig.ID, cloned.ID)
	require.NotEqual(t, orig.Type, cloned.Type)
	require.Equal(t, newID, *cloned.ID)
	require.Equal(t, newType, *cloned.Type)
	require.Equal(t, *orig.Name, *cloned.Name)
	require.Equal(t, *orig.Location, *cloned.Location)
	require.NotSame(t, orig.Location, cloned.Location)
}

func TestAzureScraperDefinitionsDiscoveryAvoidsInvalidProbes(t *testing.T) {
	fakeSubID := "sub-id-1"
	redisType := "Microsoft.Cache/redisEnterprise"
	serviceBusType := "Microsoft.ServiceBus/namespaces"
	storageType := "Microsoft.Storage/storageAccounts"
	blobServicesType := "Microsoft.Storage/storageAccounts/blobServices"
	nicType := "Microsoft.Network/networkInterfaces"

	cfg := createDefaultTestConfig()
	cfg.SubscriptionIDs = []string{fakeSubID}
	cfg.Services = []string{redisType, serviceBusType, storageType, blobServicesType, nicType}
	cfg.Metrics = NestedListAlias{
		// Case variation: lowercase for redis
		"microsoft.cache/redisenterprise": {
			"usedmemory": {"Average"},
		},
		serviceBusType: {
			"ActiveMessages": {"Total"},
		},
		storageType: {
			"UsedCapacity": {"Average"},
		},
		blobServicesType: {
			"BlobCount": {"Average"},
		},
	}

	redisID := "/subscriptions/" + fakeSubID + "/resourceGroups/rg/providers/" + redisType + "/my-redis"
	serviceBusID := "/subscriptions/" + fakeSubID + "/resourceGroups/rg/providers/" + serviceBusType + "/my-sb"
	storageID := "/subscriptions/" + fakeSubID + "/resourceGroups/rg/providers/" + storageType + "/my-storage"
	blobServicesID := "/subscriptions/" + fakeSubID + "/resourceGroups/rg/providers/" + storageType + "/my-storage/blobServices/default"
	nicID := "/subscriptions/" + fakeSubID + "/resourceGroups/rg/providers/" + nicType + "/my-nic"

	location := "eastus"
	redisName := "my-redis"
	sbName := "my-sb"
	storageName := "my-storage"
	blobName := "default"
	nicName := "my-nic"

	subscriptionsByIDMockData := newSubscriptionsByIDMockData(map[string]string{
		fakeSubID: "My Subscription",
	})
	resourceMockData := newResourcesMockData(map[string][][]*armresources.GenericResourceExpanded{
		fakeSubID: {
			{
				{ID: &redisID, Location: &location, Name: &redisName, Type: &redisType},
				{ID: &serviceBusID, Location: &location, Name: &sbName, Type: &serviceBusType},
				{ID: &storageID, Location: &location, Name: &storageName, Type: &storageType},
				{ID: &blobServicesID, Location: &location, Name: &blobName, Type: &blobServicesType},
				{ID: &nicID, Location: &location, Name: &nicName, Type: &nicType},
			},
		},
	})

	timeGrain := "PT1M"
	metricsDefinitionMockData := newMetricsDefinitionMockData(map[string][]metricsDefinitionMockInput{
		redisID: {
			{namespace: redisType, name: "usedmemory", timeGrain: timeGrain},
		},
		serviceBusID: {
			{namespace: serviceBusType, name: "ActiveMessages", timeGrain: timeGrain},
		},
		storageID: {
			{namespace: storageType, name: "UsedCapacity", timeGrain: timeGrain},
		},
		blobServicesID: {
			{namespace: blobServicesType, name: "BlobCount", timeGrain: timeGrain},
		},
		nicID: {
			{namespace: nicType, name: "BytesReceivedRate", timeGrain: timeGrain},
		},
	})

	type trackedCall struct {
		resourceURI string
		namespace   string
	}
	var mu sync.Mutex
	var probedCalls []trackedCall

	tracker := func(resourceURI string, options *armmonitor.MetricDefinitionsClientListOptions) {
		mu.Lock()
		defer mu.Unlock()
		if options != nil && options.Metricnamespace != nil {
			probedCalls = append(probedCalls, trackedCall{
				resourceURI: resourceURI,
				namespace:   *options.Metricnamespace,
			})
		}
	}

	optionsResolver := newMockClientOptionsResolverWithTracker(
		subscriptionsByIDMockData,
		getSubscriptionsMockData(),
		resourceMockData,
		metricsDefinitionMockData,
		nil,
		nil,
		tracker,
	)

	settings := receivertest.NewNopSettings(metadata.Type)
	s := &azureScraper{
		cfg:                          cfg,
		settings:                     settings.TelemetrySettings,
		mb:                           metadata.NewMetricsBuilder(cfg.MetricsBuilderConfig, settings),
		mutex:                        &sync.Mutex{},
		time:                         getTimeMock(),
		clientOptionsResolver:        optionsResolver,
		storageAccountSpecificConfig: newStorageAccountSpecificConfig(cfg.Services),
		subscriptions: map[string]*azureSubscription{
			fakeSubID: {},
		},
		resources: map[string]map[string]*azureResource{
			fakeSubID: {},
		},
	}

	s.loadResources(t.Context(), fakeSubID)
	for resID, res := range s.resources[fakeSubID] {
		s.loadMetricsDefinitions(t.Context(), fakeSubID, resID, res.resourceType)
	}

	// Verify that NO incompatible namespace probes were made across any resources.
	// Without the fix, every resource is probed with all other configured namespaces (16 invalid probes).
	assert.Empty(t, probedCalls, "expected 0 invalid namespace probes, but got: %+v", probedCalls)
}

func TestDedupAlreadyCollectedNamespaces(t *testing.T) {
	tests := []struct {
		name                 string
		metricsConfig        NestedListAlias
		discoveredNamespaces map[string]struct{}
		resourceType         string
		want                 []string
	}{
		{
			name: "skips already discovered namespace",
			metricsConfig: NestedListAlias{
				"Microsoft.Compute/virtualMachines": {},
			},
			discoveredNamespaces: map[string]struct{}{
				"microsoft.compute/virtualmachines": {},
			},
			resourceType: "Microsoft.Compute/virtualMachines",
			want:         nil,
		},
		{
			name: "skips unrelated ARM resource type to avoid 400",
			metricsConfig: NestedListAlias{
				"Microsoft.ServiceBus/namespaces": {},
			},
			discoveredNamespaces: map[string]struct{}{
				"microsoft.cache/redisenterprise": {},
			},
			resourceType: "Microsoft.Cache/redisEnterprise",
			want:         nil,
		},
		{
			name: "skips parent ARM namespace on child resource",
			metricsConfig: NestedListAlias{
				"Microsoft.Storage/storageAccounts": {},
			},
			discoveredNamespaces: map[string]struct{}{
				"microsoft.storage/storageaccounts/blobservices": {},
			},
			resourceType: "Microsoft.Storage/storageAccounts/blobServices",
			want:         nil,
		},
		{
			name: "skips child ARM namespace on parent resource",
			metricsConfig: NestedListAlias{
				"Microsoft.Storage/storageAccounts/blobServices": {},
			},
			discoveredNamespaces: map[string]struct{}{
				"microsoft.storage/storageaccounts": {},
			},
			resourceType: "Microsoft.Storage/storageAccounts",
			want:         nil,
		},
		{
			name: "retains custom metric namespace without slash",
			metricsConfig: NestedListAlias{
				"azure.vm.linux.guestmetrics": {},
			},
			discoveredNamespaces: map[string]struct{}{
				"microsoft.compute/virtualmachines": {},
			},
			resourceType: "Microsoft.Compute/virtualMachines",
			want:         []string{"azure.vm.linux.guestmetrics"},
		},
		{
			name: "retains matching ARM namespace when not yet discovered",
			metricsConfig: NestedListAlias{
				"microsoft.compute/virtualmachines": {},
			},
			discoveredNamespaces: map[string]struct{}{},
			resourceType:         "Microsoft.Compute/virtualMachines",
			want:                 []string{"microsoft.compute/virtualmachines"},
		},
		{
			name: "filters mixed configuration correctly",
			metricsConfig: NestedListAlias{
				"microsoft.compute/virtualmachines": {},
				"Microsoft.Storage/storageAccounts": {},
				"azure.vm.linux.guestmetrics":       {},
			},
			discoveredNamespaces: map[string]struct{}{
				"microsoft.compute/virtualmachines": {},
			},
			resourceType: "Microsoft.Compute/virtualMachines",
			want:         []string{"azure.vm.linux.guestmetrics"},
		},
		{
			name: "skips empty or whitespace namespace",
			metricsConfig: NestedListAlias{
				"":    {},
				"   ": {},
			},
			discoveredNamespaces: map[string]struct{}{},
			resourceType:         "Microsoft.Compute/virtualMachines",
			want:                 nil,
		},
		{
			name: "returns nil on empty resource type",
			metricsConfig: NestedListAlias{
				"azure.vm.linux.guestmetrics": {},
			},
			discoveredNamespaces: map[string]struct{}{},
			resourceType:         "",
			want:                 nil,
		},
		{
			name: "returns nil on whitespace resource type",
			metricsConfig: NestedListAlias{
				"azure.vm.linux.guestmetrics": {},
			},
			discoveredNamespaces: map[string]struct{}{},
			resourceType:         "   ",
			want:                 nil,
		},
		{
			name: "preserves original configured string without trimming when returned",
			metricsConfig: NestedListAlias{
				" azure.vm.linux.guestmetrics ": {},
			},
			discoveredNamespaces: map[string]struct{}{},
			resourceType:         "Microsoft.Compute/virtualMachines",
			want:                 []string{" azure.vm.linux.guestmetrics "},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := dedupAlreadyCollectedNamespaces(tt.metricsConfig, tt.discoveredNamespaces, tt.resourceType)
			assert.ElementsMatch(t, tt.want, got)
		})
	}
}

func TestQueryLookback(t *testing.T) {
	for _, tc := range []struct {
		name             string
		timeGrain        string
		minLookbackRange time.Duration
		expected         time.Duration
	}{
		{name: "PT1M", timeGrain: "PT1M", minLookbackRange: defaultMinLookbackRange, expected: 15 * time.Minute},
		{name: "PT5M", timeGrain: "PT5M", minLookbackRange: defaultMinLookbackRange, expected: 20 * time.Minute},
		{name: "PT15M", timeGrain: "PT15M", minLookbackRange: defaultMinLookbackRange, expected: time.Hour},
		{name: "PT30M", timeGrain: "PT30M", minLookbackRange: defaultMinLookbackRange, expected: 2 * time.Hour},
		{name: "PT1H", timeGrain: "PT1H", minLookbackRange: defaultMinLookbackRange, expected: 4 * time.Hour},
		{name: "PT6H", timeGrain: "PT6H", minLookbackRange: defaultMinLookbackRange, expected: 24 * time.Hour},
		{name: "PT12H", timeGrain: "PT12H", minLookbackRange: defaultMinLookbackRange, expected: 48 * time.Hour},
		{name: "P1D", timeGrain: "P1D", minLookbackRange: defaultMinLookbackRange, expected: 96 * time.Hour},
		{name: "unknown", timeGrain: "unknown", minLookbackRange: defaultMinLookbackRange, expected: 15 * time.Minute},
		{name: "custom range", timeGrain: "PT1M", minLookbackRange: 30 * time.Minute, expected: 30 * time.Minute},
		{name: "custom range shorter than time grains", timeGrain: "PT15M", minLookbackRange: 30 * time.Minute, expected: time.Hour},
		{name: "zero range", timeGrain: "PT1M", minLookbackRange: 0, expected: 4 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, queryLookback(tc.timeGrain, tc.minLookbackRange))
		})
	}
}

func TestKeepLastEmittedTimestamps(t *testing.T) {
	now := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	minuteKey := metricsCompositeKey{namespace: "namespace1", aggregations: "Average", timeGrain: "PT1M"}
	hourKey := metricsCompositeKey{namespace: "namespace1", aggregations: "Average", timeGrain: "PT1H"}
	newKey := metricsCompositeKey{namespace: "namespace2", aggregations: "Average", timeGrain: "PT1M"}

	previous := map[metricsCompositeKey]*azureResourceMetrics{
		// PT1M: 15m queried range plus 1m of margin.
		minuteKey: {lastEmittedTimestamps: map[string]time.Time{
			"recent":   now.Add(-5 * time.Minute),
			"boundary": now.Add(-16 * time.Minute),
			"stale":    now.Add(-17 * time.Minute),
		}},
		// PT1H: 4h queried range plus 1h of margin.
		hourKey: {lastEmittedTimestamps: map[string]time.Time{
			"recent": now.Add(-3 * time.Hour),
			"stale":  now.Add(-6 * time.Hour),
		}},
	}
	refreshed := map[metricsCompositeKey]*azureResourceMetrics{
		minuteKey: {lastEmittedTimestamps: map[string]time.Time{}},
		hourKey:   {lastEmittedTimestamps: map[string]time.Time{}},
		newKey:    {lastEmittedTimestamps: map[string]time.Time{}},
	}

	keepLastEmittedTimestamps(previous, refreshed, now, defaultMinLookbackRange)

	assert.Equal(t, map[string]time.Time{
		"recent":   now.Add(-5 * time.Minute),
		"boundary": now.Add(-16 * time.Minute),
	}, refreshed[minuteKey].lastEmittedTimestamps)
	assert.Equal(t, map[string]time.Time{
		"recent": now.Add(-3 * time.Hour),
	}, refreshed[hourKey].lastEmittedTimestamps)
	assert.Empty(t, refreshed[newKey].lastEmittedTimestamps)
}

func TestNewResourceMetricsValuesRequestOptionsTimespan(t *testing.T) {
	endTime := time.Date(2026, 2, 11, 9, 45, 1, 0, time.UTC)
	startTime := endTime.Add(-queryLookback("PT1M", defaultMinLookbackRange))

	opts := newResourceMetricsValuesRequestOptions([]string{"disk_queue_depth"}, "", "PT1M", "Average", "", 0, 1, 10, startTime, endTime)

	require.NotNil(t, opts.Timespan)
	assert.Equal(t, "2026-02-11T09:30:01Z/2026-02-11T09:45:01Z", *opts.Timespan)
	require.NotNil(t, opts.Interval)
	assert.Equal(t, "PT1M", *opts.Interval)
}
