// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobjectsreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver"

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.uber.org/zap"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiWatch "k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/k8sleaderelector"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory/informer"
	pullobserver "github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory/pull"
	watchobserver "github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory/watch"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver/internal/metadata"
)

type k8sobjectsreceiver struct {
	setting         receiver.Settings
	config          *Config
	objects         []*K8sObjectsConfig
	stopperChanList []chan struct{}
	client          dynamic.Interface
	consumer        consumer.Logs
	obsrecv         *receiverhelper.ObsReport
	storageClient   storage.Client
	mu              sync.Mutex
	cancel          context.CancelFunc
	registry        *informer.FactoryRegistry
	registryOpts    []informer.Option
	observerFunc    func(ctx context.Context, reg *informer.FactoryRegistry, object *K8sObjectsConfig) (k8sinventory.Observer, error)
	wg              sync.WaitGroup
	stopped         bool
}

func newReceiver(params receiver.Settings, config *Config, consumer consumer.Logs) (receiver.Logs, error) {
	transport := "http"

	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             params.ID,
		Transport:              transport,
		ReceiverCreateSettings: params,
	})
	if err != nil {
		return nil, err
	}

	objects := make([]*K8sObjectsConfig, len(config.Objects))
	for i, obj := range config.Objects {
		objects[i] = obj.DeepCopy()
		objects[i].exclude = make(map[apiWatch.EventType]bool)
		for _, item := range objects[i].ExcludeWatchType {
			objects[i].exclude[item] = true
		}
		if objects[i].ResourceVersion != "" && metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled() {
			params.Logger.Warn(
				"resource_version is deprecated and ignored when receiver.k8sobjects.useInformerObserver is enabled. Use `storage` to persist resourceVersion across restarts.",
				zap.String("object", objects[i].Name),
			)
		}
	}

	kr := &k8sobjectsreceiver{
		setting:  params,
		config:   config,
		objects:  objects,
		consumer: consumer,
		obsrecv:  obsrecv,
		mu:       sync.Mutex{},
	}

	if config.DropManagedFields {
		if !metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled() {
			params.Logger.Warn("drop_managed_fields has no effect unless receiver.k8sobjects.useInformerObserver is enabled.")
		} else {
			kr.registryOpts = append(kr.registryOpts, informer.WithTransform(dropManagedFields))
		}
	}

	kr.observerFunc = getObserverFunc(kr)

	return kr, nil
}

func getObserverFunc(kr *k8sobjectsreceiver) func(ctx context.Context, reg *informer.FactoryRegistry, object *K8sObjectsConfig) (k8sinventory.Observer, error) {
	return func(ctx context.Context, reg *informer.FactoryRegistry, object *K8sObjectsConfig) (k8sinventory.Observer, error) {
		obsConf := k8sinventory.Config{
			Gvr:             *object.gvr,
			Namespaces:      object.Namespaces,
			LabelSelector:   object.LabelSelector,
			FieldSelector:   object.FieldSelector,
			ResourceVersion: object.ResourceVersion,
		}

		useInformer := metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled()

		switch object.Mode {
		case k8sinventory.PullMode:
			if useInformer {
				return informer.NewPull(
					reg,
					informer.PullConfig{
						Config:           obsConf,
						Interval:         object.Interval,
						CacheSyncTimeout: kr.config.CacheSyncTimeout,
						OnSyncTimeout:    kr.syncTimeoutHandler(),
					},
					kr.setting.Logger,
					func(objects *unstructured.UnstructuredList) {
						logs := pullObjectsToLogData(objects, time.Now(), object, kr.setting.BuildInfo.Version)
						obsCtx := kr.obsrecv.StartLogsOp(ctx)
						logRecordCount := logs.LogRecordCount()
						err := kr.consumer.ConsumeLogs(obsCtx, logs)
						kr.obsrecv.EndLogsOp(obsCtx, metadata.Type.String(), logRecordCount, err)
					},
				)
			}
			return pullobserver.New(
				kr.client,
				pullobserver.Config{
					Config:   obsConf,
					Interval: object.Interval,
				},
				kr.setting.Logger,
				func(objects *unstructured.UnstructuredList) {
					logs := pullObjectsToLogData(objects, time.Now(), object, kr.setting.BuildInfo.Version)
					obsCtx := kr.obsrecv.StartLogsOp(ctx)
					logRecordCount := logs.LogRecordCount()
					err := kr.consumer.ConsumeLogs(obsCtx, logs)
					kr.obsrecv.EndLogsOp(obsCtx, metadata.Type.String(), logRecordCount, err)
				},
			)
		case k8sinventory.WatchMode:
			if useInformer {
				return informer.NewWatch(
					reg,
					informer.WatchConfig{
						Config:              obsConf,
						IncludeInitialState: kr.config.IncludeInitialState,
						Exclude:             object.exclude,
						CacheSyncTimeout:    kr.config.CacheSyncTimeout,
						StorageClient:       kr.storageClient,
						OnSyncTimeout:       kr.syncTimeoutHandler(),
					},
					kr.setting.Logger,
					func(data *apiWatch.Event) {
						logs, err := watchObjectsToLogData(data, time.Now(), object, kr.setting.BuildInfo.Version)
						if err != nil {
							kr.setting.Logger.Error("error converting objects to log data", zap.Error(err))
						} else {
							obsCtx := kr.obsrecv.StartLogsOp(ctx)
							err := kr.consumer.ConsumeLogs(obsCtx, logs)
							kr.obsrecv.EndLogsOp(obsCtx, metadata.Type.String(), 1, err)
						}
					},
				)
			}
			return watchobserver.New(
				kr.client,
				watchobserver.Config{
					Config:              obsConf,
					IncludeInitialState: kr.config.IncludeInitialState,
					Exclude:             object.exclude,
				},
				kr.setting.Logger,
				kr.storageClient,
				func(data *apiWatch.Event) {
					logs, err := watchObjectsToLogData(data, time.Now(), object, kr.setting.BuildInfo.Version)
					if err != nil {
						kr.setting.Logger.Error("error converting objects to log data", zap.Error(err))
					} else {
						obsCtx := kr.obsrecv.StartLogsOp(ctx)
						err := kr.consumer.ConsumeLogs(obsCtx, logs)
						kr.obsrecv.EndLogsOp(obsCtx, metadata.Type.String(), 1, err)
					}
				},
			)
		}
		return nil, fmt.Errorf("invalid observer mode: %s", object.Mode)
	}
}

func (kr *k8sobjectsreceiver) Start(ctx context.Context, host component.Host) error {
	client, err := kr.config.getDynamicClient()
	if err != nil {
		return err
	}
	kr.client = client

	// Initialize storage client for resource version persistence if storage is configured
	if kr.config.Storage != nil {
		storageClient, storageErr := getStorageClient(ctx, host, kr.config.Storage, kr.setting.ID)
		if storageErr != nil {
			return fmt.Errorf("failed to get storage client: %w", storageErr)
		}
		kr.storageClient = storageClient
	}

	// Validate objects against K8s API
	validObjects, err := kr.config.getValidObjects()
	if err != nil {
		return err
	}

	var validConfigs []*K8sObjectsConfig
	for _, object := range kr.objects {
		gvrs, ok := validObjects[object.Name]
		if !ok {
			availableResource := make([]string, 0, len(validObjects))
			for k := range validObjects {
				availableResource = append(availableResource, k)
			}
			err = fmt.Errorf("resource not found: %s. Available resources in cluster: %v", object.Name, availableResource)
			if handlerErr := kr.handleError(err, ""); handlerErr != nil {
				return handlerErr
			}
			continue
		}

		gvr := gvrs[0]
		for i := range gvrs {
			if gvrs[i].Group == object.Group {
				gvr = gvrs[i]
				break
			}
		}

		object.gvr = gvr
		validConfigs = append(validConfigs, object)
	}

	if len(validConfigs) == 0 {
		err = errors.New("no valid Kubernetes objects found to watch")
		return err
	}

	if kr.config.K8sLeaderElector != nil {
		k8sLeaderElector := host.GetExtensions()[*kr.config.K8sLeaderElector]
		if k8sLeaderElector == nil {
			return fmt.Errorf("unknown k8s leader elector %q", kr.config.K8sLeaderElector)
		}

		kr.setting.Logger.Info("registering the receiver in leader election")
		elector, ok := k8sLeaderElector.(k8sleaderelector.LeaderElection)
		if !ok {
			return fmt.Errorf("the extension %T is not implement k8sleaderelector.LeaderElection", k8sLeaderElector)
		}

		// Register callbacks with the leader elector extension. These callbacks remain active
		// for the lifetime of the receiver, allowing it to restart when leadership is regained.
		elector.SetCallBackFuncs(
			func(ctx context.Context) {
				cctx, cancel := context.WithCancel(ctx)
				var registry *informer.FactoryRegistry
				if metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled() {
					registry = informer.NewFactoryRegistry(kr.client, kr.config.WatchSyncPeriod, kr.registryOpts...)
				}
				kr.mu.Lock()
				if kr.stopped {
					kr.mu.Unlock()
					cancel()
					if registry != nil {
						registry.Shutdown()
					}
					return
				}
				kr.cancel = cancel
				kr.registry = registry
				kr.mu.Unlock()
				for i, err := range kr.startObjects(cctx, registry, validConfigs, false) {
					if err != nil {
						kr.setting.Logger.Error("Could not start receiver for object type", zap.String("object", validConfigs[i].Name), zap.Error(err))
					}
				}
				kr.setting.Logger.Info("Object Receiver started as leader")
			},
			func() {
				// Tear down observers on leader loss so a leadership regain
				// gets a fresh registry. Stays reversible: no permanent stop.
				kr.setting.Logger.Info("no longer leader, stopping")
				kr.stopObservers()
			},
		)
	} else {
		cctx, cancel := context.WithCancel(ctx)
		var registry *informer.FactoryRegistry
		if metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled() {
			registry = informer.NewFactoryRegistry(kr.client, kr.config.WatchSyncPeriod, kr.registryOpts...)
		}
		kr.mu.Lock()
		kr.cancel = cancel
		kr.registry = registry
		kr.mu.Unlock()
		if err := errors.Join(kr.startObjects(cctx, registry, validConfigs, true)...); err != nil {
			return err
		}
	}

	return nil
}

// stopObservers tears down the current leader term: cancels the term context,
// stops observers, and shuts down the factory registry.
func (kr *k8sobjectsreceiver) stopObservers() {
	kr.mu.Lock()
	cancel := kr.cancel
	registry := kr.registry
	kr.cancel = nil
	kr.registry = nil
	kr.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	kr.stopWatches()
	if registry != nil {
		registry.Shutdown()
	}
}

func (kr *k8sobjectsreceiver) Shutdown(ctx context.Context) error {
	kr.setting.Logger.Info("Object Receiver stopped")
	kr.mu.Lock()
	kr.stopped = true
	kr.mu.Unlock()

	kr.stopObservers()

	if kr.storageClient != nil {
		if err := kr.storageClient.Close(ctx); err != nil {
			kr.setting.Logger.Error("failed to close storage client", zap.Error(err))
		}
	}

	return nil
}

func (kr *k8sobjectsreceiver) stopWatches() {
	kr.mu.Lock()
	for _, stopperChan := range kr.stopperChanList {
		close(stopperChan)
	}
	kr.stopperChanList = nil
	kr.mu.Unlock()
	kr.wg.Wait()
}

func (kr *k8sobjectsreceiver) start(ctx context.Context, reg *informer.FactoryRegistry, object *K8sObjectsConfig) error {
	// Handle exclude_namespaces: compile regexes and filter namespaces
	// TODO: when using informers, we should find a way to get just the metadata.name of the namespace, and then filter on that
	if len(object.ExcludeNamespaces) > 0 {
		allNamespaces, err := kr.client.Resource(schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}).List(ctx, metav1.ListOptions{})
		if err != nil {
			kr.setting.Logger.Error("failed to list namespaces", zap.Error(err))
			return err
		}
		compiledRegexes := make([]*regexp.Regexp, 0, len(object.ExcludeNamespaces))
		for _, pattern := range object.ExcludeNamespaces {
			re, err := regexp.Compile(pattern.Regex)
			if err != nil {
				kr.setting.Logger.Error("failed to compile regex "+pattern.Regex, zap.Error(err))
				continue
			}
			compiledRegexes = append(compiledRegexes, re)
		}
		for _, ns := range allNamespaces.Items {
			excluded := false
			for _, re := range compiledRegexes {
				if re.MatchString(ns.GetName()) {
					excluded = true
					break
				}
			}
			if !excluded {
				object.Namespaces = append(object.Namespaces, ns.GetName())
			}
		}

		kr.setting.Logger.Info("Collecting from namespaces", zap.Strings("namespaces", object.Namespaces))
	}

	obs, err := kr.observerFunc(ctx, reg, object)
	if err != nil {
		return err
	}

	stopChan, err := kr.startObserver(ctx, obs, object)
	if err != nil {
		return err
	}
	kr.mu.Lock()
	kr.stopperChanList = append(kr.stopperChanList, stopChan)
	kr.mu.Unlock()

	return nil
}

// startObjects starts an observer for each object and returns their errors in object order.
// Up to cache_sync_parallelism objects start and wait for cache sync at the same time.
// When starting one at a time, stopOnError stops at the first error.
//
// Running start concurrently is safe: each goroutine owns its *K8sObjectsConfig,
// stopperChanList is guarded by kr.mu, the registry serializes informer creation,
// SetTransform and factory start under its own lock, each observer has its own
// checkpointer, and the dynamic client, consumer, obsreport, storage client and
// kr.wg are safe for concurrent use.
func (kr *k8sobjectsreceiver) startObjects(ctx context.Context, reg *informer.FactoryRegistry, objects []*K8sObjectsConfig, stopOnError bool) []error {
	errs := make([]error, len(objects))
	parallelism := kr.config.CacheSyncParallelism
	if parallelism <= 1 {
		for i, object := range objects {
			errs[i] = kr.start(ctx, reg, object)
			if errs[i] != nil && stopOnError {
				break
			}
		}
		return errs
	}

	sem := make(chan struct{}, parallelism)
	var wg sync.WaitGroup
	for i, object := range objects {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			errs[i] = kr.start(ctx, reg, object)
		})
	}
	wg.Wait()
	return errs
}

func (kr *k8sobjectsreceiver) startObserver(ctx context.Context, obs k8sinventory.Observer, object *K8sObjectsConfig) (chan struct{}, error) {
	if object.Mode != k8sinventory.PullMode || object.InitialDelay <= 0 {
		return obs.Start(ctx, &kr.wg)
	}

	stopChan := make(chan struct{})
	kr.wg.Go(func() {
		timer := time.NewTimer(object.InitialDelay)
		defer timer.Stop()

		select {
		case <-timer.C:
		case <-stopChan:
			return
		case <-ctx.Done():
			return
		}

		observerStopChan, err := obs.Start(ctx, &kr.wg)
		if err != nil {
			kr.setting.Logger.Error("failed to start observer after initial delay",
				zap.String("object", object.Name), zap.Error(err))
			return
		}
		select {
		case <-stopChan:
			close(observerStopChan)
		case <-ctx.Done():
		}
	})

	return stopChan, nil
}

// syncTimeoutHandler lets ignore/silent error_mode keep waiting for cache sync in the
// background instead of failing the start. It returns nil for propagate.
func (kr *k8sobjectsreceiver) syncTimeoutHandler() func(error) {
	if kr.config.ErrorMode == PropagateError {
		return nil
	}
	return func(err error) {
		_ = kr.handleError(err, "informer cache not synced, still waiting")
	}
}

// dropManagedFields is an informer transform that removes metadata.managedFields.
func dropManagedFields(obj any) (any, error) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		u.SetManagedFields(nil)
	}
	return obj, nil
}

// handleError handles errors according to the configured error mode
func (kr *k8sobjectsreceiver) handleError(err error, msg string) error {
	if err == nil {
		return nil
	}

	switch kr.config.ErrorMode {
	case PropagateError:
		if msg != "" {
			return fmt.Errorf("%s: %w", msg, err)
		}
		return err
	case IgnoreError:
		if msg != "" {
			kr.setting.Logger.Info(msg, zap.Error(err))
		} else {
			kr.setting.Logger.Info(err.Error())
		}
		return nil
	case SilentError:
		return nil
	default:
		// This shouldn't happen as we validate ErrorMode during config validation
		return fmt.Errorf("invalid error_mode %q: %w", kr.config.ErrorMode, err)
	}
}

func getStorageClient(ctx context.Context, host component.Host, storageID *component.ID, componentID component.ID) (storage.Client, error) {
	if storageID == nil {
		return storage.NewNopClient(), nil
	}

	extension, ok := host.GetExtensions()[*storageID]
	if !ok {
		return nil, fmt.Errorf("storage extension '%s' not found", storageID)
	}

	storageExtension, ok := extension.(storage.Extension)
	if !ok {
		return nil, fmt.Errorf("non-storage extension '%s' found", storageID)
	}

	// Make storage immune to component renames that add underscores to the component type.
	// This is a workaround for https://github.com/open-telemetry/opentelemetry-collector/issues/14988.
	normalizedComponentType := strings.ReplaceAll(componentID.Type().String(), "_", "")
	normalizedComponentID := component.MustNewIDWithName(normalizedComponentType, componentID.Name())
	return storageExtension.GetClient(ctx, component.KindReceiver, normalizedComponentID, "")
}
