// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azuremonitorreceiver"

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/monitor/armmonitor"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v4"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions/v2"
	"github.com/huandu/go-clone"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azuremonitorreceiver/internal/metadata"
)

var (
	timeGrains = map[string]int64{
		"PT1M":  60,
		"PT5M":  300,
		"PT15M": 900,
		"PT30M": 1800,
		"PT1H":  3600,
		"PT6H":  21600,
		"PT12H": 43200,
		"P1D":   86400,
	}
	aggregations = []string{
		"Average",
		"Count",
		"Maximum",
		"Minimum",
		"Total",
	}
)

const (
	attributeLocation      = "location"
	attributeName          = "name"
	attributeResourceGroup = "resource_group"
	attributeResourceType  = "type"
	attributeTimeGrain     = "timegrain"
	metadataPrefix         = "metadata_"
	tagPrefix              = "tags_"
	truncateTimeGrain      = time.Minute
	filterAllAggregations  = "*"
	storageAccountType     = "Microsoft.Storage/storageAccounts"
)

// queryLookback returns how far back in time metric values of the given time grain are queried:
// four time grains, and at least minLookbackRange. Values that were already emitted are skipped,
// so a wide range does not produce duplicates.
func queryLookback(timeGrain string, minLookbackRange time.Duration) time.Duration {
	return max(4*time.Duration(timeGrains[timeGrain])*time.Second, minLookbackRange)
}

// azureSubscription is an extract of armsubscriptions.Subscription.
// It designates a common structure between complex structures retrieved from the AP
// and simple subscriptions ids that you can find in config.
type azureSubscription struct {
	SubscriptionID   string
	DisplayName      string
	resourcesUpdated time.Time
}

type azureResource struct {
	attributes                map[string]*string
	metricsByCompositeKey     map[metricsCompositeKey]*azureResourceMetrics
	metricsDefinitionsUpdated time.Time
	tags                      map[string]*string
	resourceType              *string
}

type metricsCompositeKey struct {
	namespace    string
	dimensions   string // comma separated sorted dimensions
	aggregations string // comma separated sorted aggregations
	timeGrain    string
}

type azureResourceMetrics struct {
	metrics               []string
	metricsValuesUpdated  time.Time
	lastEmittedTimestamps map[string]time.Time
}

type void struct{}

type timeNowIface interface {
	Now() time.Time
}

type timeWrapper struct{}

func (*timeWrapper) Now() time.Time {
	return time.Now()
}

func logDataPointDelay(logger *zap.Logger, resourceID, metricName string, collectionTime, dataPointTimestamp time.Time) {
	logger.Debug(
		"Emitting Azure Metric data point",
		zap.String("resource_id", resourceID),
		zap.String("metric_name", metricName),
		zap.Time("collection_time", collectionTime),
		zap.Time("data_point_timestamp", dataPointTimestamp),
		zap.Duration("data_point_delay", collectionTime.Sub(dataPointTimestamp)),
	)
}

type storageAccountSpecificConfig struct {
	askedBlobServices  bool
	askedFileServices  bool
	askedQueueServices bool
	askedTableServices bool
}

func newStorageAccountSpecificConfig(services []string) storageAccountSpecificConfig {
	return storageAccountSpecificConfig{
		askedBlobServices:  slices.IndexFunc(services, func(s string) bool { return strings.EqualFold(s, "Microsoft.Storage/storageAccounts/blobServices") }) != -1,
		askedFileServices:  slices.IndexFunc(services, func(s string) bool { return strings.EqualFold(s, "Microsoft.Storage/storageAccounts/fileServices") }) != -1,
		askedQueueServices: slices.IndexFunc(services, func(s string) bool { return strings.EqualFold(s, "Microsoft.Storage/storageAccounts/queueServices") }) != -1,
		askedTableServices: slices.IndexFunc(services, func(s string) bool { return strings.EqualFold(s, "Microsoft.Storage/storageAccounts/tableServices") }) != -1,
	}
}

func newScraper(conf *Config, settings receiver.Settings) *azureScraper {
	return &azureScraper{
		cfg:                          conf,
		settings:                     settings.TelemetrySettings,
		mb:                           metadata.NewMetricsBuilder(conf.MetricsBuilderConfig, settings),
		mutex:                        &sync.Mutex{},
		time:                         &timeWrapper{},
		clientOptionsResolver:        newClientOptionsResolver(conf.Cloud),
		storageAccountSpecificConfig: newStorageAccountSpecificConfig(conf.Services),
	}
}

type azureScraper struct {
	cred azcore.TokenCredential

	cfg      *Config
	settings component.TelemetrySettings
	// resources on which we'll collect metrics. Stored by resource id and subscription id.
	resources map[string]map[string]*azureResource
	// subscriptions on which we'll look up resources. Stored by subscription id.
	subscriptions        map[string]*azureSubscription
	subscriptionsUpdated time.Time
	mb                   *metadata.MetricsBuilder

	mutex                        *sync.Mutex
	time                         timeNowIface
	clientOptionsResolver        ClientOptionsResolver
	storageAccountSpecificConfig storageAccountSpecificConfig
}

func (s *azureScraper) start(_ context.Context, host component.Host) (err error) {
	if s.cred, err = loadCredentials(s.settings.Logger, s.cfg, host); err != nil {
		return err
	}

	s.subscriptions = map[string]*azureSubscription{}
	s.resources = map[string]map[string]*azureResource{}

	return err
}

func (s *azureScraper) loadSubscription(sub azureSubscription) {
	s.resources[sub.SubscriptionID] = make(map[string]*azureResource)
	s.subscriptions[sub.SubscriptionID] = &azureSubscription{
		SubscriptionID: sub.SubscriptionID,
		DisplayName:    sub.DisplayName,
	}
}

func (s *azureScraper) unloadSubscription(id string) {
	s.settings.Logger.Debug("Unloading subscription", zap.String("subscription_id", id))
	delete(s.resources, id)
	delete(s.subscriptions, id)
}

func (s *azureScraper) scrape(ctx context.Context) (pmetric.Metrics, error) {
	s.loadSubscriptions(ctx)

	for subscriptionID, subscription := range s.subscriptions {
		s.loadResources(ctx, subscriptionID)

		resourcesIDsWithDefinitions := make(chan string)
		go func(subscriptionID string) {
			defer close(resourcesIDsWithDefinitions)
			for resourceID, res := range s.resources[subscriptionID] {
				s.loadMetricsDefinitions(ctx, subscriptionID, resourceID, res.resourceType)
				resourcesIDsWithDefinitions <- resourceID
			}
		}(subscriptionID)

		var wg sync.WaitGroup
		for resourceID := range resourcesIDsWithDefinitions {
			wg.Add(1)
			go func(subscriptionID, resourceID string) {
				defer wg.Done()
				s.loadMetricsValues(ctx, subscriptionID, resourceID)
			}(subscriptionID, resourceID)
		}

		wg.Wait()

		// Once all metrics has been collected for one subscription, we move to the next.
		// We need to keep it synchronous to have the subscription id in resource attributes and not metrics attributes.
		// It can be revamped later if we need to parallelize more, but currently, resource emit is not thread safe.
		rb := s.mb.NewResourceBuilder()
		rb.SetAzuremonitorTenantID(s.cfg.TenantID)
		rb.SetAzuremonitorSubscriptionID(subscriptionID)
		rb.SetAzuremonitorSubscription(subscription.DisplayName)
		s.mb.EmitForResource(metadata.WithResource(rb.Emit()))
	}
	return s.mb.Emit(), nil
}

func (s *azureScraper) loadSubscriptions(ctx context.Context) {
	s.settings.Logger.Debug("Loading the list of Azure Subscriptions", zap.Bool("discover_subscriptions", s.cfg.DiscoverSubscriptions))
	if time.Since(s.subscriptionsUpdated).Seconds() < s.cfg.CacheResources {
		s.settings.Logger.Debug("Azure subscriptions are cached, skipping refresh")
		return
	}

	// Subscriptions discovery enabled or not, we'll need a client.
	// - If enabled, to get the subscription list
	// - If not, to get more info about the subscription
	// The only case where it won't be needed is when we don't want the subscription name in resource attributes.
	armSubscriptionClient, clientErr := armsubscriptions.NewClient(s.cred, s.clientOptionsResolver.GetArmSubscriptionsClientOptions())
	if clientErr != nil {
		s.settings.Logger.Error("Failed to initialize the client for Azure Subscriptions",
			zap.Error(clientErr))
		return
	}

	// Make a special case for when we only have subscription ids configured (discovery disabled)
	if !s.cfg.DiscoverSubscriptions {
		for _, subID := range s.cfg.SubscriptionIDs {
			// we don't need additional info,
			// => It simply load the subscription id
			if !s.cfg.MetricsBuilderConfig.ResourceAttributes.AzuremonitorSubscription.Enabled {
				s.loadSubscription(azureSubscription{
					SubscriptionID: subID,
				})
				continue
			}

			// We need additional info,
			// => It makes some get requests
			resp, err := armSubscriptionClient.Get(ctx, subID, &armsubscriptions.ClientGetOptions{})
			logFields := []zap.Field{zap.String("subscription_id", subID)}
			if err != nil {
				logFields = append(logFields, zap.Error(err))
				s.settings.Logger.Error("Failed to collect Subscription info from Azure", logFields...)
				return
			}
			logFields = append(logFields, zap.String("subscription_display_name", *resp.DisplayName))
			s.settings.Logger.Debug("Collected Subscription info from Azure", logFields...)
			s.loadSubscription(azureSubscription{
				SubscriptionID: *resp.SubscriptionID,
				DisplayName:    *resp.DisplayName,
			})
		}
		s.subscriptionsUpdated = time.Now()
		s.settings.Logger.Info("Loaded the list of Azure Subscriptions",
			zap.Int("subscriptions_count", len(s.subscriptions)))
		return
	}

	// Prepare a map of existing subscriptions to detect removed ones later
	existingSubscriptions := map[string]void{}
	for id := range s.subscriptions {
		existingSubscriptions[id] = void{}
	}

	opts := &armsubscriptions.ClientListOptions{}
	pager := armSubscriptionClient.NewListPager(opts)
	page := 0
	for pager.More() {
		nextResult, err := pager.NextPage(ctx)
		logFields := []zap.Field{zap.Int("page", page)}
		if err != nil {
			logFields = append(logFields, zap.Error(err))
			s.settings.Logger.Error("Failed to collect Subscription list from Azure", logFields...)
			return
		}
		logFields = append(logFields, zap.Int("subscriptions_count", len(nextResult.Value)))
		s.settings.Logger.Debug("Collected Subscription list page from Azure", logFields...)
		page++

		for _, subscription := range nextResult.Value {
			s.loadSubscription(azureSubscription{
				SubscriptionID: *subscription.SubscriptionID,
				DisplayName:    *subscription.DisplayName,
			})
			delete(existingSubscriptions, *subscription.SubscriptionID)
		}
	}

	// Unload subscriptions that are no longer present
	if len(existingSubscriptions) > 0 {
		for idToDelete := range existingSubscriptions {
			s.unloadSubscription(idToDelete)
		}
	}

	s.subscriptionsUpdated = time.Now()
	s.settings.Logger.Info("Loaded the list of Azure Subscriptions",
		zap.Int("subscriptions_count", len(s.subscriptions)),
		zap.Int("deleted_subscriptions_count", len(existingSubscriptions)))
}

func (s *azureScraper) loadResources(ctx context.Context, subscriptionID string) {
	s.settings.Logger.Debug("Loading the list of Azure Resources",
		zap.String("subscription_id", subscriptionID))
	if time.Since(s.subscriptions[subscriptionID].resourcesUpdated).Seconds() < s.cfg.CacheResources {
		s.settings.Logger.Debug("Azure Resources are cached, skipping refresh",
			zap.String("subscription_id", subscriptionID))
		return
	}

	clientResources, clientErr := armresources.NewClient(subscriptionID, s.cred, s.clientOptionsResolver.GetArmResourceClientOptions(subscriptionID))
	if clientErr != nil {
		s.settings.Logger.Error("Failed to initialize the client for Azure Resources",
			zap.String("subscription_id", subscriptionID),
			zap.Error(clientErr))
		return
	}

	// Prepare a map of existing resources to detect removed ones later
	existingResources := map[string]void{}
	for id := range s.resources[subscriptionID] {
		existingResources[id] = void{}
	}

	// Prepare the tags filter to apply on resources later on.
	// TODO: We don't need to do it per subscription. It can be done upper in the code to improve performances.
	tagsFilterMap := getTagsFilterMap(s.cfg.AppendTagsAsAttributes)

	// Prepare the options to get the resource list.
	filter := s.getResourcesFilter()
	opts := &armresources.ClientListOptions{
		Filter: &filter,
	}

	pager := clientResources.NewListPager(opts)
	page := 0
	for pager.More() {
		nextResult, err := pager.NextPage(ctx)

		logFields := []zap.Field{
			zap.String("subscription_id", subscriptionID),
			zap.String("filter", filter),
			zap.Int("page", page),
		}
		if err != nil {
			logFields = append(logFields, zap.Error(err))
			s.settings.Logger.Error("Failed to collect Resource list from Azure", logFields...)
			return
		}
		logFields = append(logFields, zap.Int("resources_count", len(nextResult.Value)))
		s.settings.Logger.Debug("Collected Resource list from Azure", logFields...)
		page++

		resources := filterResourcesByTags(nextResult.Value, s.cfg.ResourceTags)

		for _, resource := range s.processResources(resources) {
			if _, ok := s.resources[subscriptionID][*resource.ID]; !ok {
				resourceGroup := getResourceGroupFromID(*resource.ID)
				attributes := map[string]*string{
					attributeName:          resource.Name,
					attributeResourceGroup: &resourceGroup,
					attributeResourceType:  resource.Type,
				}
				if resource.Location != nil {
					attributes[attributeLocation] = resource.Location
				}
				s.resources[subscriptionID][*resource.ID] = &azureResource{
					attributes:   attributes,
					tags:         filterResourceTags(tagsFilterMap, resource.Tags),
					resourceType: resource.Type,
				}
			}
			delete(existingResources, *resource.ID)
		}
	}

	// Unload resources that are no longer present
	if len(existingResources) > 0 {
		for idToDelete := range existingResources {
			delete(s.resources[subscriptionID], idToDelete)
		}
	}

	s.subscriptions[subscriptionID].resourcesUpdated = time.Now()
	s.settings.Logger.Info("Loaded the list of Azure Resources",
		zap.String("subscription_id", subscriptionID),
		zap.Int("resources_count", len(s.resources[subscriptionID])),
		zap.Int("deleted_resources_count", len(existingResources)))
}

// processResources is a workaround specially done for the storageAccount metrics.
// Every StorageAccount resources have some implicit sub resources (/blobServices/default, fileServices/default, etc...) that are not returned by the API.
// We need to add them manually to the resources and resourceTypes map.
// Note that we do that hack only if the user has asked the sub resource types explicitly in the services config.
// Example:
// For each resource with id .../Microsoft.Storage/storageAccount/myResource of type Microsoft.Storage/storageAccount,
// It will create a fake resource with id .../Microsoft.Storage/storageAccount/myResource/blobServices/default of type Microsoft.Storage/storageAccounts/blobServices.
// TODO: duplicate
func (s *azureScraper) processResources(resources []*armresources.GenericResourceExpanded) []*armresources.GenericResourceExpanded {
	var subTypeResources []*armresources.GenericResourceExpanded
	for _, resource := range resources {
		subTypeResources = append(subTypeResources, resource)
		if resource != nil && resource.Type != nil && *resource.Type == storageAccountType {
			if s.storageAccountSpecificConfig.askedBlobServices {
				if r := buildSubTypeResource(*resource, "Microsoft.Storage/storageAccounts/blobServices", fmt.Sprintf("%s/blobServices/default", *resource.ID)); r != nil {
					subTypeResources = append(subTypeResources, r)
				}
			}
			if s.storageAccountSpecificConfig.askedFileServices {
				if r := buildSubTypeResource(*resource, "Microsoft.Storage/storageAccounts/fileServices", fmt.Sprintf("%s/fileServices/default", *resource.ID)); r != nil {
					subTypeResources = append(subTypeResources, r)
				}
			}
			if s.storageAccountSpecificConfig.askedQueueServices {
				if r := buildSubTypeResource(*resource, "Microsoft.Storage/storageAccounts/queueServices", fmt.Sprintf("%s/queueServices/default", *resource.ID)); r != nil {
					subTypeResources = append(subTypeResources, r)
				}
			}
			if s.storageAccountSpecificConfig.askedTableServices {
				if r := buildSubTypeResource(*resource, "Microsoft.Storage/storageAccounts/tableServices", fmt.Sprintf("%s/tableServices/default", *resource.ID)); r != nil {
					subTypeResources = append(subTypeResources, r)
				}
			}
		}
	}
	return subTypeResources
}

// buildSubTypeResource creates a virtual new resource with given type and ID.
// The rest of the attributes (location, tags, etc...) are copied from the original resource.
func buildSubTypeResource(orig armresources.GenericResourceExpanded, newType, newID string) *armresources.GenericResourceExpanded {
	cloned := clone.Clone(orig).(armresources.GenericResourceExpanded)
	cloned.ID = &newID
	cloned.Type = &newType
	return &cloned
}

func getResourceGroupFromID(id string) string {
	s := regexp.MustCompile(`/resourcegroups/([^/]+)/`)
	match := s.FindStringSubmatch(strings.ToLower(id))

	if len(match) == 2 {
		return match[1]
	}
	return ""
}

func (s *azureScraper) getResourcesFilter() string {
	// TODO: switch to parsing services from
	// https://learn.microsoft.com/en-us/azure/azure-monitor/essentials/metrics-supported
	resourcesTypeFilter := strings.Join(s.cfg.Services, "' or resourceType eq '")

	resourcesGroupFilterString := ""
	if len(s.cfg.ResourceGroups) > 0 {
		resourcesGroupFilterString = fmt.Sprintf(" and (resourceGroup eq '%s')",
			strings.Join(s.cfg.ResourceGroups, "' or resourceGroup eq  '"))
	}

	return fmt.Sprintf("(resourceType eq '%s')%s", resourcesTypeFilter, resourcesGroupFilterString)
}

func (s *azureScraper) loadMetricsDefinitions(ctx context.Context, subscriptionID, resourceID string, resourceType *string) {
	s.settings.Logger.Debug("Loading the list of Azure Metrics Definitions",
		zap.String("resource_id", resourceID),
		zap.String("subscription_id", subscriptionID))
	if time.Since(s.resources[subscriptionID][resourceID].metricsDefinitionsUpdated).Seconds() < s.cfg.CacheResourcesDefinitions {
		s.settings.Logger.Debug("Azure Metrics Definitions are cached, skipping refresh",
			zap.String("resource_id", resourceID),
			zap.String("subscription_id", subscriptionID))
		return
	}

	// Prepare the map of metrics by composite key.
	previousMetrics := s.resources[subscriptionID][resourceID].metricsByCompositeKey
	s.resources[subscriptionID][resourceID].metricsByCompositeKey = map[metricsCompositeKey]*azureResourceMetrics{}

	clientMetricsDefinitions, clientErr := armmonitor.NewMetricDefinitionsClient(subscriptionID, s.cred, s.clientOptionsResolver.GetArmMonitorClientOptions())
	if clientErr != nil {
		s.settings.Logger.Error("Failed to initialize the client for Azure Metrics definitions",
			zap.Error(clientErr))
		return
	}

	// discoveredNamespaces tracks namespaces returned by the default (no-filter) call
	// so we can skip redundant namespace-filtered calls for those namespaces.
	discoveredNamespaces := map[string]struct{}{}

	s.collectMetricDefinitions(ctx, subscriptionID, resourceID, clientMetricsDefinitions, nil, discoveredNamespaces)

	var resType string
	if resourceType != nil {
		resType = *resourceType
	}

	// The Azure Monitor MetricDefinitions API only returns custom metric namespace
	// definitions (e.g. "azure.vm.linux.guestmetrics" published by AMA/MetricsExtension)
	// when the metricnamespace query parameter is set explicitly. Make additional calls
	// only for namespaces applicable to this resource that were not already returned
	// by the default call above.
	for _, configNamespace := range dedupAlreadyCollectedNamespaces(s.cfg.Metrics, discoveredNamespaces, resType) {
		opts := &armmonitor.MetricDefinitionsClientListOptions{
			Metricnamespace: new(configNamespace),
		}
		s.collectMetricDefinitions(ctx, subscriptionID, resourceID, clientMetricsDefinitions, opts, nil)
	}

	keepLastEmittedTimestamps(previousMetrics, s.resources[subscriptionID][resourceID].metricsByCompositeKey, s.time.Now().UTC(), s.cfg.MinLookbackRange)
	s.resources[subscriptionID][resourceID].metricsDefinitionsUpdated = time.Now()
	s.settings.Logger.Info("Loaded the list of Azure Metrics Definitions",
		zap.Int("metrics_definitions_count", len(s.resources[subscriptionID][resourceID].metricsByCompositeKey)),
		zap.String("resource_id", resourceID),
		zap.String("subscription_id", subscriptionID))
}

// collectMetricDefinitions pages through a MetricDefinitions pager and registers each
// metric definition into the resource's metricsByCompositeKey map.
// discoveredNamespaces, when non-nil, is populated with the lowercased namespaces seen in
// the response so callers can skip redundant follow-up calls.
func (s *azureScraper) collectMetricDefinitions(
	ctx context.Context,
	subscriptionID, resourceID string,
	client *armmonitor.MetricDefinitionsClient,
	opts *armmonitor.MetricDefinitionsClientListOptions,
	discoveredNamespaces map[string]struct{},
) {
	pager := client.NewListPager(resourceID, opts)
	page := 0
	for pager.More() {
		nextResult, err := pager.NextPage(ctx)

		logFields := []zap.Field{
			zap.String("resource_id", resourceID),
			zap.String("subscription_id", subscriptionID),
			zap.Int("page", page),
		}
		if err != nil {
			logFields = append(logFields, zap.Error(err))
			s.settings.Logger.Error("Failed to collect Azure Definitions list from Azure", logFields...)
			return
		}
		logFields = append(logFields, zap.Int("definitions_count", len(nextResult.Value)))
		s.settings.Logger.Debug("Collected Azure Metrics Definitions list from Azure", logFields...)
		page++

		for _, v := range nextResult.Value {
			metricName := *v.Name.Value
			metricNamespace := *v.Namespace

			if discoveredNamespaces != nil {
				discoveredNamespaces[strings.ToLower(metricNamespace)] = struct{}{}
			}

			metricAggregations := getMetricAggregations(metricNamespace, metricName, s.cfg.Metrics, convertAggregationsToStr(v.SupportedAggregationTypes))
			if len(metricAggregations) == 0 {
				continue
			}

			timeGrain := getMetricTimeGrain(metricNamespace, metricName, s.cfg.TimeGrainOverrides, *v.MetricAvailabilities[0].TimeGrain)
			dimensions := filterDimensions(v.Dimensions, s.cfg.Dimensions, *s.resources[subscriptionID][resourceID].resourceType, metricName)
			compositeKey := metricsCompositeKey{
				namespace:    metricNamespace,
				timeGrain:    timeGrain,
				dimensions:   serializeDimensions(dimensions),
				aggregations: strings.Join(metricAggregations, ","),
			}
			s.loadMetricsDefinition(subscriptionID, resourceID, metricName, compositeKey)
		}
	}
}

func (s *azureScraper) loadMetricsDefinition(subscriptionID, resourceID, metricName string, compositeKey metricsCompositeKey) {
	s.settings.Logger.Debug("Loading metric definition",
		zap.String("dimensions", compositeKey.dimensions),
		zap.String("aggregations", compositeKey.aggregations),
		zap.String("timegrain", compositeKey.timeGrain),
		zap.String("metric", metricName),
		zap.String("resource_id", resourceID),
		zap.String("subscription_id", subscriptionID))
	if _, ok := s.resources[subscriptionID][resourceID].metricsByCompositeKey[compositeKey]; ok {
		s.resources[subscriptionID][resourceID].metricsByCompositeKey[compositeKey].metrics = append(
			s.resources[subscriptionID][resourceID].metricsByCompositeKey[compositeKey].metrics, metricName,
		)
	} else {
		s.resources[subscriptionID][resourceID].metricsByCompositeKey[compositeKey] = &azureResourceMetrics{
			metrics:               []string{metricName},
			lastEmittedTimestamps: make(map[string]time.Time),
		}
	}
}

func (s *azureScraper) loadMetricsValues(ctx context.Context, subscriptionID, resourceID string) {
	s.settings.Logger.Debug("Loading the Azure Metrics",
		zap.String("resource_id", resourceID),
		zap.String("subscription_id", subscriptionID))
	res := *s.resources[subscriptionID][resourceID]
	collectionTime := s.time.Now().UTC()
	updatedAt := collectionTime.Truncate(truncateTimeGrain)

	clientMetricsValues, clientErr := armmonitor.NewMetricsClient(subscriptionID, s.cred, s.clientOptionsResolver.GetArmMonitorClientOptions())
	if clientErr != nil {
		s.settings.Logger.Error("Failed to initialize the client for Azure Metrics",
			zap.String("resource_id", resourceID),
			zap.String("subscription_id", subscriptionID),
			zap.Error(clientErr))
		return
	}

	for compositeKey, metricsByGrain := range res.metricsByCompositeKey {
		if updatedAt.Sub(metricsByGrain.metricsValuesUpdated).Seconds() < float64(timeGrains[compositeKey.timeGrain]) {
			continue
		}
		metricsByGrain.metricsValuesUpdated = updatedAt

		start := 0

		for start < len(metricsByGrain.metrics) {
			end := min(start+s.cfg.MaximumNumberOfMetricsInACall, len(metricsByGrain.metrics))

			opts := newResourceMetricsValuesRequestOptions(
				metricsByGrain.metrics,
				compositeKey.dimensions,
				compositeKey.timeGrain,
				compositeKey.aggregations,
				compositeKey.namespace,
				start,
				end,
				s.cfg.MaximumNumberOfRecordsPerResource,
				collectionTime.Add(-queryLookback(compositeKey.timeGrain, s.cfg.MinLookbackRange)),
				collectionTime,
			)

			result, err := clientMetricsValues.List(
				ctx,
				resourceID,
				&opts,
			)
			logFields := []zap.Field{
				zap.Any("metrics", metricsByGrain.metrics[start:end]),
				zap.String("metrics_namespace", compositeKey.namespace),
				zap.String("dimensions", compositeKey.dimensions),
				zap.String("aggregations", compositeKey.aggregations),
				zap.String("timegrain", compositeKey.timeGrain),
				zap.String("resource_id", resourceID),
				zap.String("subscription_id", subscriptionID),
			}
			if err != nil {
				logFields = append(logFields, zap.Error(err))
				s.settings.Logger.Error("Failed to collect Azure Metrics values from Azure", logFields...)
				return
			}

			start = end

			logFields = append(logFields, zap.Int("metrics_count", len(result.Value)))
			s.settings.Logger.Debug("Collected Azure Metrics values from Azure", logFields...)

			if metricsByGrain.lastEmittedTimestamps == nil {
				metricsByGrain.lastEmittedTimestamps = make(map[string]time.Time)
			}

			for _, metric := range result.Value {
				for _, timeseriesElement := range metric.Timeseries {
					if timeseriesElement.Data == nil {
						continue
					}
					attributes := map[string]*string{}
					maps.Copy(attributes, res.attributes)
					for _, value := range timeseriesElement.Metadatavalues {
						name := metadataPrefix + *value.Name.Value
						attributes[name] = value.Value
					}
					for tagName, value := range res.tags {
						name := tagPrefix + tagName
						attributes[name] = value
					}
					attributes[attributeTimeGrain] = &compositeKey.timeGrain

					var metricName string
					if metric.Name != nil && metric.Name.Value != nil {
						metricName = *metric.Name.Value
					}
					tsKeyPrefix := resourceID + "#" + metricName + "#" + serializeArmMetadataValues(timeseriesElement.Metadatavalues)

					for _, metricValue := range timeseriesElement.Data {
						// Skip timestamps without a value: their value may be published later, and
						// recording them as emitted would skip it.
						if metricValue == nil || metricValue.TimeStamp == nil || !armMetricValueIsNotEmpty(metricValue) {
							continue
						}
						t := *metricValue.TimeStamp

						lastTime, exists := metricsByGrain.lastEmittedTimestamps[tsKeyPrefix]
						if !exists || t.After(lastTime) {
							s.processTimeseriesData(resourceID, metric, metricValue, attributes, collectionTime)
							metricsByGrain.lastEmittedTimestamps[tsKeyPrefix] = t
						}
					}
				}
			}
		}
	}
	s.settings.Logger.Info("Loaded the Azure Metrics",
		zap.String("resource_id", resourceID),
		zap.String("subscription_id", subscriptionID))
}

func newResourceMetricsValuesRequestOptions(
	metrics []string,
	dimensionsStr string,
	timeGrain string,
	aggregationsStr string,
	namespace string,
	start int,
	end int,
	top int32,
	startTime time.Time,
	endTime time.Time,
) armmonitor.MetricsClientListOptions {
	opts := armmonitor.MetricsClientListOptions{
		Metricnames: new(strings.Join(metrics[start:end], ",")),
		Interval:    new(timeGrain),
		Timespan:    new(startTime.Format(time.RFC3339) + "/" + endTime.Format(time.RFC3339)),
		Aggregation: new(aggregationsStr),
		Top:         new(top),
		Filter:      buildDimensionsFilter(dimensionsStr),
	}
	if namespace != "" {
		opts.Metricnamespace = new(namespace)
	}
	return opts
}

// keepLastEmittedTimestamps copies the emitted timestamps of the metrics definitions loaded
// before a refresh to the refreshed ones, so values that were already emitted are not emitted again.
// Timestamps older than the queried range, plus one time grain of margin for bucket alignment, are
// dropped: Azure can't return them anymore, and keeping them would make the map grow forever
// with series that no longer exist.
func keepLastEmittedTimestamps(previous, refreshed map[metricsCompositeKey]*azureResourceMetrics, now time.Time, minLookbackRange time.Duration) {
	for compositeKey, metrics := range refreshed {
		previousMetrics, ok := previous[compositeKey]
		if !ok {
			continue
		}
		timeGrain := time.Duration(timeGrains[compositeKey.timeGrain]) * time.Second
		oldestQueried := now.Add(-queryLookback(compositeKey.timeGrain, minLookbackRange) - timeGrain)
		maps.DeleteFunc(previousMetrics.lastEmittedTimestamps, func(_ string, t time.Time) bool {
			return t.Before(oldestQueried)
		})
		metrics.lastEmittedTimestamps = previousMetrics.lastEmittedTimestamps
	}
}

func armMetricValueIsNotEmpty(metricValue *armmonitor.MetricValue) bool {
	return metricValue.Average != nil || metricValue.Count != nil || metricValue.Maximum != nil || metricValue.Minimum != nil || metricValue.Total != nil
}

func (s *azureScraper) processTimeseriesData(
	resourceID string,
	metric *armmonitor.Metric,
	metricValue *armmonitor.MetricValue,
	attributes map[string]*string,
	collectionTime time.Time,
) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	dataPointTimestamp := *metricValue.TimeStamp
	ts := pcommon.NewTimestampFromTime(dataPointTimestamp)
	metricName := *metric.Name.Value
	loggedDelay := false

	aggregationsData := []struct {
		name  string
		value *float64
	}{
		{"Average", metricValue.Average},
		{"Count", metricValue.Count},
		{"Maximum", metricValue.Maximum},
		{"Minimum", metricValue.Minimum},
		{"Total", metricValue.Total},
	}
	for _, aggregation := range aggregationsData {
		if aggregation.value != nil {
			if !loggedDelay {
				logDataPointDelay(s.settings.Logger, resourceID, metricName, collectionTime, dataPointTimestamp)
				loggedDelay = true
			}
			s.mb.AddDataPoint(
				resourceID,
				metricName,
				aggregation.name,
				convertUnitToUCUM(string(*metric.Unit)),
				attributes,
				ts,
				*aggregation.value,
			)
		}
	}
}

// getMetricAggregations returns a list of aggregations for a given namespace/metric.
// Two parameters are considered to know the aggregation to choose
// - a filter (given in configuration)
// - a list of supported aggregations (given by the API)
// If one namespace/metrics combination matches a provided filter,
// > Then it returns the aggregations in the filter
// > Otherwise it returns all supported aggregations.
// Note that a special filter * is supported to return all supported aggregations explicitly.
// /!\ It does not control the aggregations in the filters. If it's not in the supported list, it still lets it pass.
func getMetricAggregations(metricNamespace, metricName string, filters NestedListAlias, supportedAggregations []string) []string {
	// default behavior when no metric filters specified: pass all metrics with all aggregations
	if len(filters) == 0 {
		return supportedAggregations
	}

	metricsFilters, ok := mapFindInsensitive(filters, metricNamespace)
	// metric namespace isn't found, or it's empty: pass all metrics from the namespace
	if !ok || len(metricsFilters) == 0 {
		return supportedAggregations
	}

	aggregationsFilters, ok := mapFindInsensitive(metricsFilters, metricName)
	// if the target metric is absent in the metrics map: filter out metric
	if !ok {
		return []string{}
	}
	// allow all aggregations if others are not specified
	if len(aggregationsFilters) == 0 || slices.Contains(aggregationsFilters, filterAllAggregations) {
		return supportedAggregations
	}

	// collect known aggregations without filtering on supported
	var out []string
	for _, filter := range aggregationsFilters {
		for _, aggregation := range aggregations {
			if strings.EqualFold(aggregation, filter) {
				out = append(out, aggregation)
			}
		}
	}

	return out
}

func getMetricTimeGrain(metricNamespace, metricName string, overrides MetricTimeGrainOverrides, defaultTimeGrain string) string {
	namespaceOverrides, ok := mapFindInsensitive(overrides, metricNamespace)
	if !ok {
		return defaultTimeGrain
	}

	timeGrain, ok := mapFindInsensitive(namespaceOverrides, metricName)
	if !ok {
		return defaultTimeGrain
	}

	return strings.ToUpper(timeGrain)
}

func convertAggregationsToStr(aggregations []*armmonitor.AggregationType) []string {
	var result []string
	for _, aggr := range aggregations {
		result = append(result, string(*aggr))
	}
	return result
}

func mapFindInsensitive[T any](m map[string]T, key string) (T, bool) {
	for k, v := range m {
		if strings.EqualFold(key, k) {
			return v, true
		}
	}

	var got T
	return got, false
}

// getTagsFilterMap returns a map used to filter tags.
// Each user-configured tag key is normalized to lowercase and added to the map for case-insensitive lookup.
func getTagsFilterMap(appendTagsAsAttributes []string) (tagsFilterMap map[string]struct{}) {
	tagsFilterMap = make(map[string]struct{}, len(appendTagsAsAttributes))
	for _, v := range appendTagsAsAttributes {
		tagsFilterMap[strings.ToLower(v)] = struct{}{}
	}
	return tagsFilterMap
}

// filterResourceTags filter out resource tags according to configured tag list (append_tags_as_attributes)
func filterResourceTags(tagFilterList map[string]struct{}, resourceTags map[string]*string) map[string]*string {
	if _, includeAll := tagFilterList["*"]; includeAll {
		return resourceTags
	}

	// wildcard not found. include only configured tags
	includedTags := make(map[string]*string, len(resourceTags))
	for tagName, value := range resourceTags {
		if _, ok := tagFilterList[strings.ToLower(tagName)]; ok {
			includedTags[tagName] = value
		}
	}

	return includedTags
}

func serializeArmMetadataValues(metadataValues []*armmonitor.MetadataValue) string {
	if len(metadataValues) == 0 {
		return ""
	}
	parts := make([]string, 0, len(metadataValues))
	for _, val := range metadataValues {
		if val.Name != nil && val.Name.Value != nil && val.Value != nil {
			parts = append(parts, *val.Name.Value+"="+*val.Value)
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

// dedupAlreadyCollectedNamespaces returns configured metric namespaces that require an
// explicit Definitions query for the given resourceType.
//
//  1. Namespaces already discovered by the default call are skipped.
//  2. ARM resource types ("<provider>/<type>") for other services are skipped to prevent 400 BadRequest.
//  3. Custom metric namespaces (e.g. "azure.vm.linux.guestmetrics", which do not contain '/')
//     are retained because Azure Monitor only returns their definitions when explicitly requested.
func dedupAlreadyCollectedNamespaces(metricsConfig NestedListAlias, discoveredNamespaces map[string]struct{}, resourceType string) []string {
	resourceType = strings.TrimSpace(resourceType)
	if resourceType == "" {
		return nil
	}

	var toCollect []string
	for configNamespace := range metricsConfig {
		trimmed := strings.TrimSpace(configNamespace)
		if trimmed == "" {
			continue
		}
		if _, found := discoveredNamespaces[strings.ToLower(trimmed)]; found {
			continue
		}
		if strings.Contains(trimmed, "/") && !strings.EqualFold(trimmed, resourceType) {
			continue
		}
		toCollect = append(toCollect, configNamespace)
	}
	return toCollect
}
