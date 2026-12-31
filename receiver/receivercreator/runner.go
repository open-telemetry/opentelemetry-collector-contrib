// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package receivercreator // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/receivercreator"

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"

	"github.com/spf13/cast"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/extension/xextension/storage"
	"go.opentelemetry.io/collector/pipeline"
	rcvr "go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/xreceiver"
	"go.uber.org/multierr"
	"go.uber.org/zap"
)

// runner starts and stops receiver instances.
type runner interface {
	// start a metrics receiver instance from its static config and discovered config.
	start(receiver receiverConfig, discoveredConfig userConfigMap, consumer *enhancingConsumer) (component.Component, error)
	// effectiveConfig returns the config a receiver would be started with: its static config
	// merged with the discovered config.
	effectiveConfig(receiver receiverConfig, discoveredConfig userConfigMap) (map[string]any, error)
	// shutdown a receiver.
	shutdown(rcvr component.Component) error
	// removeStorage removes the data that a stopped receiver kept in the given storage extension.
	removeStorage(rcvr component.Component, storageID component.ID) error
}

// receiverRunner handles starting/stopping of a concrete subreceiver instance.
type receiverRunner struct {
	logger      *zap.Logger
	params      rcvr.Settings
	idNamespace component.ID
	host        host
	receivers   map[string]*wrappedReceiver
	lock        *sync.Mutex
}

func newReceiverRunner(params rcvr.Settings, host host) *receiverRunner {
	return &receiverRunner{
		logger:      params.Logger,
		params:      params,
		idNamespace: params.ID,
		host:        host,
		receivers:   map[string]*wrappedReceiver{},
		lock:        &sync.Mutex{},
	}
}

var _ runner = (*receiverRunner)(nil)

func (run *receiverRunner) start(
	receiver receiverConfig,
	discoveredConfig userConfigMap,
	consumer *enhancingConsumer,
) (component.Component, error) {
	factory := run.host.GetFactory(component.KindReceiver, receiver.id.Type())

	if factory == nil {
		return nil, fmt.Errorf("unable to lookup factory for receiver %q", receiver.id.String())
	}

	receiverFactory := factory.(rcvr.Factory)

	cfg, targetEndpoint, err := run.loadRuntimeReceiverConfig(receiverFactory, receiver, discoveredConfig)
	if err != nil {
		return nil, err
	}

	// Sets dynamically created receiver to something like receiver_creator/1/redis{endpoint="localhost:6380"}/<EndpointID>.
	id := component.NewIDWithName(factory.Type(), fmt.Sprintf("%s/%s{endpoint=%q}/%s", receiver.id.Name(), run.idNamespace, targetEndpoint, receiver.endpointID))

	wr := &wrappedReceiver{id: id}
	var createError error
	if consumer.logs != nil {
		if wr.logs, err = run.createLogsRuntimeReceiver(receiverFactory, id, cfg, consumer); err != nil {
			if errors.Is(err, pipeline.ErrSignalNotSupported) {
				run.logger.Info("instantiated receiver doesn't support logs", zap.String("receiver", receiver.id.String()), zap.Error(err))
				wr.logs = nil
			} else {
				createError = multierr.Combine(createError, err)
			}
		}
	}
	if consumer.metrics != nil {
		if wr.metrics, err = run.createMetricsRuntimeReceiver(receiverFactory, id, cfg, consumer); err != nil {
			if errors.Is(err, pipeline.ErrSignalNotSupported) {
				run.logger.Info("instantiated receiver doesn't support metrics", zap.String("receiver", receiver.id.String()), zap.Error(err))
				wr.metrics = nil
			} else {
				createError = multierr.Combine(createError, err)
			}
		}
	}
	if consumer.traces != nil {
		if wr.traces, err = run.createTracesRuntimeReceiver(receiverFactory, id, cfg, consumer); err != nil {
			if errors.Is(err, pipeline.ErrSignalNotSupported) {
				run.logger.Info("instantiated receiver doesn't support traces", zap.String("receiver", receiver.id.String()), zap.Error(err))
				wr.traces = nil
			} else {
				createError = multierr.Combine(createError, err)
			}
		}
	}
	if consumer.profiles != nil {
		if wr.profiles, err = run.createProfilesRuntimeReceiver(receiverFactory, id, cfg, consumer); err != nil {
			if errors.Is(err, pipeline.ErrSignalNotSupported) {
				run.logger.Info("instantiated receiver doesn't support profiles", zap.String("receiver", receiver.id.String()), zap.Error(err))
				wr.profiles = nil
			} else {
				createError = multierr.Combine(createError, err)
			}
		}
	}

	if createError != nil {
		return nil, fmt.Errorf("failed creating endpoint-derived receiver: %w", createError)
	}

	if err = wr.Start(context.Background(), run.host); err != nil {
		return nil, fmt.Errorf("failed starting endpoint-derived receiver: %w", err)
	}

	return wr, nil
}

func (run *receiverRunner) effectiveConfig(receiver receiverConfig, discoveredConfig userConfigMap) (map[string]any, error) {
	factory := run.host.GetFactory(component.KindReceiver, receiver.id.Type())
	if factory == nil {
		return nil, fmt.Errorf("unable to lookup factory for receiver %q", receiver.id.String())
	}

	// The merge changes the discovered config, which is still needed to start the receiver.
	mergedConfig, _, err := mergeTemplatedAndDiscoveredConfigs(factory.(rcvr.Factory), receiver.config, maps.Clone(discoveredConfig))
	if err != nil {
		return nil, fmt.Errorf("failed to merge constituent template configs: %w", err)
	}
	return mergedConfig.ToStringMap(), nil
}

// removeStorage removes the data that the given stopped receiver kept in the storage extension.
// It deletes every key of the client the receiver gets with an empty storage name, which is what
// the filelog receiver uses. The receivers built on pkg/stanza store their data under the type
// without underscores, so both forms of the ID are cleared.
func (run *receiverRunner) removeStorage(rcvr component.Component, storageID component.ID) error {
	wr, ok := rcvr.(*wrappedReceiver)
	if !ok {
		return nil
	}
	ext, ok := run.host.GetExtensions()[storageID].(storage.Extension)
	if !ok {
		return fmt.Errorf("extension %q is not a storage extension", storageID)
	}
	ids := []component.ID{wr.id}
	if stripped := withoutTypeUnderscores(wr.id); stripped != wr.id {
		ids = append(ids, stripped)
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, clearClient(ext, id))
	}
	return errors.Join(errs...)
}

func clearClient(ext storage.Extension, id component.ID) (err error) {
	ctx := context.Background()
	client, err := ext.GetClient(ctx, component.KindReceiver, id, "")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, client.Close(ctx)) }()
	walker, ok := client.(storage.Walker)
	if !ok {
		return fmt.Errorf("the storage client of %q cannot list its keys", id)
	}
	return walker.Walk(ctx, func(key string, _ []byte) ([]*storage.Operation, error) {
		return []*storage.Operation{storage.DeleteOperation(key)}, nil
	})
}

// withoutTypeUnderscores returns the ID with the underscores removed from its type.
func withoutTypeUnderscores(id component.ID) component.ID {
	typ, err := component.NewType(strings.ReplaceAll(id.Type().String(), "_", ""))
	if err != nil {
		return id
	}
	return component.NewIDWithName(typ, id.Name())
}

// storageID returns the storage extension that a receiver config names, if any.
func storageID(cfg map[string]any) (component.ID, bool) {
	var text string
	switch v := cfg["storage"].(type) {
	case string:
		text = v
	case component.ID:
		return v, true
	case *component.ID:
		if v == nil {
			return component.ID{}, false
		}
		return *v, true
	default:
		return component.ID{}, false
	}
	var id component.ID
	if err := id.UnmarshalText([]byte(text)); err != nil {
		return component.ID{}, false
	}
	return id, true
}

// shutdown the given receiver.
func (*receiverRunner) shutdown(rcvr component.Component) error {
	return rcvr.Shutdown(context.Background())
}

// loadRuntimeReceiverConfig loads the given receiverTemplate merged with config values
// that may have been discovered at runtime.
func (*receiverRunner) loadRuntimeReceiverConfig(
	factory rcvr.Factory,
	receiver receiverConfig,
	discoveredConfig userConfigMap,
) (component.Config, string, error) {
	// remove dynamically added "endpoint" field if not supported by receiver
	mergedConfig, targetEndpoint, err := mergeTemplatedAndDiscoveredConfigs(factory, receiver.config, discoveredConfig)
	if err != nil {
		return nil, targetEndpoint, fmt.Errorf("failed to merge constituent template configs: %w", err)
	}

	receiverCfg := factory.CreateDefaultConfig()
	if err := mergedConfig.Unmarshal(receiverCfg); err != nil {
		return nil, "", fmt.Errorf("failed to load %q template config: %w", receiver.id.String(), err)
	}
	if err := confmap.Validate(receiverCfg); err != nil {
		return nil, "", fmt.Errorf("invalid runtime receiver config: receivers::%s: %w", receiver.id, err)
	}
	return receiverCfg, targetEndpoint, nil
}

// mergeTemplateAndDiscoveredConfigs will unify the templated and discovered configs,
// setting the `endpoint` field from the discovered one if 1. not specified by the user
// and 2. determined to be supported (by trial and error of unmarshalling a temp intermediary).
func mergeTemplatedAndDiscoveredConfigs(factory rcvr.Factory, templated, discovered userConfigMap) (*confmap.Conf, string, error) {
	targetEndpoint := cast.ToString(templated[endpointConfigKey])
	if _, endpointSet := discovered[tmpSetEndpointConfigKey]; endpointSet {
		delete(discovered, tmpSetEndpointConfigKey)
		targetEndpoint = cast.ToString(discovered[endpointConfigKey])

		// confirm the endpoint we've added is supported, removing if not
		endpointConfig := confmap.NewFromStringMap(map[string]any{
			endpointConfigKey: targetEndpoint,
		})
		if err := endpointConfig.Unmarshal(factory.CreateDefaultConfig()); err != nil {
			// we assume that the error is due to unused keys in the config, so we need to remove endpoint key
			delete(discovered, endpointConfigKey)
		}
	}
	discoveredConfig := confmap.NewFromStringMap(discovered)
	templatedConfig := confmap.NewFromStringMap(templated)

	// Merge in discoveredConfig containing values discovered at runtime.
	if err := templatedConfig.Merge(discoveredConfig); err != nil {
		return nil, targetEndpoint, fmt.Errorf("failed to merge template config from discovered runtime values: %w", err)
	}
	return templatedConfig, targetEndpoint, nil
}

// createLogsRuntimeReceiver creates a receiver that is discovered at runtime.
func (run *receiverRunner) createLogsRuntimeReceiver(
	factory rcvr.Factory,
	id component.ID,
	cfg component.Config,
	nextConsumer consumer.Logs,
) (rcvr.Logs, error) {
	runParams := run.params
	runParams.Logger = runParams.Logger.With(zap.String("name", id.String()))
	runParams.ID = id
	return factory.CreateLogs(context.Background(), runParams, cfg, nextConsumer)
}

// createMetricsRuntimeReceiver creates a receiver that is discovered at runtime.
func (run *receiverRunner) createMetricsRuntimeReceiver(
	factory rcvr.Factory,
	id component.ID,
	cfg component.Config,
	nextConsumer consumer.Metrics,
) (rcvr.Metrics, error) {
	runParams := run.params
	runParams.Logger = runParams.Logger.With(zap.String("name", id.String()))
	runParams.ID = id
	return factory.CreateMetrics(context.Background(), runParams, cfg, nextConsumer)
}

// createTracesRuntimeReceiver creates a receiver that is discovered at runtime.
func (run *receiverRunner) createTracesRuntimeReceiver(
	factory rcvr.Factory,
	id component.ID,
	cfg component.Config,
	nextConsumer consumer.Traces,
) (rcvr.Traces, error) {
	runParams := run.params
	runParams.Logger = runParams.Logger.With(zap.String("name", id.String()))
	runParams.ID = id
	return factory.CreateTraces(context.Background(), runParams, cfg, nextConsumer)
}

// createProfilesRuntimeReceiver creates a receiver that is discovered at runtime.
func (run *receiverRunner) createProfilesRuntimeReceiver(
	factory rcvr.Factory,
	id component.ID,
	cfg component.Config,
	nextConsumer xconsumer.Profiles,
) (xreceiver.Profiles, error) {
	xFactory, ok := factory.(xreceiver.Factory)
	if !ok {
		return nil, pipeline.ErrSignalNotSupported
	}
	runParams := run.params
	runParams.Logger = runParams.Logger.With(zap.String("name", id.String()))
	runParams.ID = id
	return xFactory.CreateProfiles(context.Background(), runParams, cfg, nextConsumer)
}

var _ component.Component = (*wrappedReceiver)(nil)

type wrappedReceiver struct {
	id       component.ID
	logs     rcvr.Logs
	metrics  rcvr.Metrics
	traces   rcvr.Traces
	profiles xreceiver.Profiles
}

func (w *wrappedReceiver) Start(ctx context.Context, host component.Host) error {
	var err error
	for _, r := range []component.Component{w.logs, w.metrics, w.traces, w.profiles} {
		if r != nil {
			if e := r.Start(ctx, host); e != nil {
				err = multierr.Combine(err, e)
			}
		}
	}
	return err
}

func (w *wrappedReceiver) Shutdown(ctx context.Context) error {
	var err error
	for _, r := range []component.Component{w.logs, w.metrics, w.traces, w.profiles} {
		if r != nil {
			if e := r.Shutdown(ctx); e != nil {
				err = multierr.Combine(err, e)
			}
		}
	}
	return err
}
