// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobjectsreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver"

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/strmatch"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiWatch "k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver/internal/metadata"
)

const (
	defaultPullInterval     time.Duration     = time.Hour
	defaultMode             k8sinventory.Mode = k8sinventory.PullMode
	defaultCacheSyncTimeout                   = 10 * time.Second
	// minWatchSyncPeriod matches client-go's minimum resync period; smaller values are raised to it.
	minWatchSyncPeriod = time.Second
)

var modeMap = map[k8sinventory.Mode]bool{
	k8sinventory.PullMode:  true,
	k8sinventory.WatchMode: true,
}

type ErrorMode string

const (
	PropagateError ErrorMode = "propagate"
	IgnoreError    ErrorMode = "ignore"
	SilentError    ErrorMode = "silent"
)

type K8sObjectsConfig struct {
	Name              string               `mapstructure:"name"`
	Group             string               `mapstructure:"group"`
	Namespaces        []string             `mapstructure:"namespaces"`
	ExcludeNamespaces []strmatch.Config    `mapstructure:"exclude_namespaces"`
	Mode              k8sinventory.Mode    `mapstructure:"mode"`
	LabelSelector     string               `mapstructure:"label_selector"`
	FieldSelector     string               `mapstructure:"field_selector"`
	Interval          time.Duration        `mapstructure:"interval"`
	InitialDelay      time.Duration        `mapstructure:"initial_delay"`
	ResourceVersion   string               `mapstructure:"resource_version"`
	ExcludeWatchType  []apiWatch.EventType `mapstructure:"exclude_watch_type"`
	exclude           map[apiWatch.EventType]bool
	gvr               *schema.GroupVersionResource
}

type Config struct {
	APIConfig k8sconfig.APIConfig `mapstructure:",squash"`

	Interval            time.Duration       `mapstructure:"interval"`
	Objects             []*K8sObjectsConfig `mapstructure:"objects"`
	Storage             *component.ID       `mapstructure:"storage"`
	ErrorMode           ErrorMode           `mapstructure:"error_mode"`
	IncludeInitialState bool                `mapstructure:"include_initial_state"`
	CacheSyncTimeout    time.Duration       `mapstructure:"cache_sync_timeout"`
	DropManagedFields   bool                `mapstructure:"drop_managed_fields"`
	// WatchSyncPeriod is the informer resync period. Each period, every cached object of a
	// watch-mode resource is re-emitted as a MODIFIED event. 0 disables resync.
	WatchSyncPeriod time.Duration `mapstructure:"watch_sync_period"`
	// CacheSyncParallelism is how many objects start and wait for their informer cache to
	// sync at the same time. 1 starts them one after another. It only limits starts that wait
	// for sync: with error_mode ignore or silent, syncs run in the background without a limit.
	CacheSyncParallelism int `mapstructure:"cache_sync_parallelism"`

	K8sLeaderElector *component.ID `mapstructure:"k8s_leader_elector"`

	// For mocking purposes only.
	makeDiscoveryClient func() (discovery.ServerResourcesInterface, error)
	makeDynamicClient   func() (dynamic.Interface, error)
}

func (c *Config) Validate() error {
	if err := c.APIConfig.Validate(); err != nil {
		return err
	}

	switch c.ErrorMode {
	case PropagateError, IgnoreError, SilentError:
	default:
		return fmt.Errorf("invalid error_mode %q: must be one of 'propagate', 'ignore', or 'silent'", c.ErrorMode)
	}

	if c.Interval < 0 {
		return errors.New("interval must not be negative")
	}

	if metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled() {
		if c.CacheSyncTimeout == 0 {
			c.CacheSyncTimeout = defaultCacheSyncTimeout
		} else if c.CacheSyncTimeout < 0 {
			return errors.New("cache_sync_timeout must be positive")
		}
	}

	if c.CacheSyncParallelism < 1 {
		return errors.New("cache_sync_parallelism must be at least 1")
	}
	if c.CacheSyncParallelism > 1 && !metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled() {
		return fmt.Errorf("cache_sync_parallelism requires the %s feature gate", metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.ID())
	}

	if c.WatchSyncPeriod < 0 {
		return errors.New("watch_sync_period must not be negative")
	}
	if c.WatchSyncPeriod > 0 {
		if !metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.IsEnabled() {
			return fmt.Errorf("watch_sync_period requires the %s feature gate", metadata.ReceiverK8sobjectsUseInformerObserverFeatureGate.ID())
		}
		if c.WatchSyncPeriod < minWatchSyncPeriod {
			return fmt.Errorf("watch_sync_period must be at least %s", minWatchSyncPeriod)
		}
	}

	for _, object := range c.Objects {
		if object.Mode == "" {
			object.Mode = defaultMode
		} else if _, ok := modeMap[object.Mode]; !ok {
			return fmt.Errorf("invalid mode: %v", object.Mode)
		}

		if object.Interval < 0 {
			return errors.New("objects[*].interval must not be negative")
		}

		if object.Mode == k8sinventory.PullMode && object.Interval == 0 {
			if c.Interval != 0 {
				object.Interval = c.Interval
			} else {
				object.Interval = defaultPullInterval
			}
		}

		if object.Mode == k8sinventory.PullMode && len(object.ExcludeWatchType) != 0 {
			return errors.New("the Exclude config can only be used with watch mode")
		}

		if object.Mode == k8sinventory.WatchMode && object.InitialDelay != 0 {
			return errors.New("initial_delay can only be used with pull mode")
		}

		if object.Mode == k8sinventory.PullMode && object.InitialDelay > 0 && object.InitialDelay >= object.Interval {
			return errors.New("initial_delay must be less than interval")
		}

		if c.Storage != nil && object.ResourceVersion != "" {
			return errors.New("resource_version cannot be set on an object when storage is configured for persistence")
		}

		if object.Mode == k8sinventory.PullMode && c.IncludeInitialState {
			return errors.New("include_initial_state can only be used with watch mode")
		}

		if len(object.ExcludeNamespaces) != 0 && len(object.Namespaces) != 0 {
			return errors.New("namespaces and exclude_namespaces cannot both be set at the same time")
		}
	}
	return nil
}

func (c *Config) getDiscoveryClient() (discovery.ServerResourcesInterface, error) {
	if c.makeDiscoveryClient != nil {
		return c.makeDiscoveryClient()
	}

	client, err := k8sconfig.MakeClient(c.APIConfig)
	if err != nil {
		return nil, err
	}

	return client.Discovery(), nil
}

func (c *Config) getDynamicClient() (dynamic.Interface, error) {
	if c.makeDynamicClient != nil {
		return c.makeDynamicClient()
	}

	return k8sconfig.MakeDynamicClient(c.APIConfig)
}

func (c *Config) getValidObjects() (map[string][]*schema.GroupVersionResource, error) {
	dc, err := c.getDiscoveryClient()
	if err != nil {
		return nil, err
	}

	res, err := dc.ServerPreferredResources()
	if err != nil {
		// Check if Partial result is returned from discovery client, that means some API servers have issues,
		// but we can still continue, as we check for the needed groups later in Validate function.
		if res != nil && !discovery.IsGroupDiscoveryFailedError(err) {
			return nil, err
		}
	}

	validObjects := make(map[string][]*schema.GroupVersionResource)

	for _, group := range res {
		split := strings.Split(group.GroupVersion, "/")
		if len(split) == 1 && group.GroupVersion == "v1" {
			split = []string{"", "v1"}
		}
		for i := range group.APIResources {
			resource := &group.APIResources[i]
			validObjects[resource.Name] = append(validObjects[resource.Name], &schema.GroupVersionResource{
				Group:    split[0],
				Version:  split[1],
				Resource: resource.Name,
			})
		}
	}
	return validObjects, nil
}

func (k *K8sObjectsConfig) DeepCopy() *K8sObjectsConfig {
	copied := &K8sObjectsConfig{
		Name:              k.Name,
		Group:             k.Group,
		Mode:              k.Mode,
		LabelSelector:     k.LabelSelector,
		FieldSelector:     k.FieldSelector,
		Interval:          k.Interval,
		InitialDelay:      k.InitialDelay,
		ResourceVersion:   k.ResourceVersion,
		ExcludeNamespaces: k.ExcludeNamespaces,
	}

	copied.Namespaces = make([]string, len(k.Namespaces))
	if k.Namespaces != nil {
		copy(copied.Namespaces, k.Namespaces)
	}

	copied.ExcludeWatchType = make([]apiWatch.EventType, len(k.ExcludeWatchType))
	if k.ExcludeWatchType != nil {
		copy(copied.ExcludeWatchType, k.ExcludeWatchType)
	}

	copied.exclude = make(map[apiWatch.EventType]bool)
	maps.Copy(copied.exclude, k.exclude)

	if k.gvr != nil {
		copied.gvr = &schema.GroupVersionResource{
			Group:    k.gvr.Group,
			Version:  k.gvr.Version,
			Resource: k.gvr.Resource,
		}
	}

	return copied
}
