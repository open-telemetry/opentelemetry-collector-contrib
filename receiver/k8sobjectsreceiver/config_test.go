// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobjectsreceiver

import (
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.opentelemetry.io/collector/strmatch"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiWatch "k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/discovery"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sinventory"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/k8sobjectsreceiver/internal/metadata"
)

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id       component.ID
		expected *Config
	}{
		{
			id: component.NewIDWithName(metadata.Type, ""),
			expected: &Config{
				APIConfig: k8sconfig.APIConfig{
					AuthType: k8sconfig.AuthTypeServiceAccount,
				},
				Objects: []*K8sObjectsConfig{
					{
						Name:          "pods",
						Mode:          k8sinventory.PullMode,
						Interval:      time.Hour,
						InitialDelay:  10 * time.Minute,
						FieldSelector: "status.phase=Running",
						LabelSelector: "environment in (production),tier in (frontend)",
					},
					{
						Name:       "events",
						Mode:       k8sinventory.WatchMode,
						Namespaces: []string{"default"},
						Group:      "events.k8s.io",
						ExcludeWatchType: []apiWatch.EventType{
							apiWatch.Deleted,
						},
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "pull_with_resource"),
			expected: &Config{
				APIConfig: k8sconfig.APIConfig{
					AuthType: k8sconfig.AuthTypeServiceAccount,
				},
				Objects: []*K8sObjectsConfig{
					{
						Name:            "pods",
						Mode:            k8sinventory.PullMode,
						ResourceVersion: "1",
						Interval:        time.Hour,
						InitialDelay:    5 * time.Minute,
					},
					{
						Name:     "events",
						Mode:     k8sinventory.PullMode,
						Interval: time.Hour,
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "watch_with_resource"),
			expected: &Config{
				APIConfig: k8sconfig.APIConfig{
					AuthType: k8sconfig.AuthTypeServiceAccount,
				},
				Objects: []*K8sObjectsConfig{
					{
						Name:            "events",
						Mode:            k8sinventory.WatchMode,
						Namespaces:      []string{"default"},
						Group:           "events.k8s.io",
						ResourceVersion: "",
					},
					{
						Name:            "events",
						Mode:            k8sinventory.WatchMode,
						Namespaces:      []string{"default"},
						Group:           "events.k8s.io",
						ResourceVersion: "2",
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "top_level_interval"),
			expected: &Config{
				APIConfig: k8sconfig.APIConfig{
					AuthType: k8sconfig.AuthTypeServiceAccount,
				},
				Interval: 30 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{
						Name:     "pods",
						Mode:     k8sinventory.PullMode,
						Interval: 30 * time.Minute, // resolved from top-level during Validate
					},
					{
						Name:     "nodes",
						Mode:     k8sinventory.PullMode,
						Interval: 5 * time.Minute, // per-resource override
					},
				},
			},
		},
		{
			id: component.NewIDWithName(metadata.Type, "drop_managed_fields"),
			expected: &Config{
				APIConfig: k8sconfig.APIConfig{
					AuthType: k8sconfig.AuthTypeServiceAccount,
				},
				DropManagedFields: true,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.WatchMode,
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.id.String(), func(t *testing.T) {
			cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
			require.NoError(t, err)

			factory := NewFactory()
			cfg := factory.CreateDefaultConfig().(*Config)

			sub, err := cm.Sub(tt.id.String())
			require.NoError(t, err)
			require.NoError(t, sub.Unmarshal(cfg))

			assert.Equal(t, tt.expected.APIConfig.AuthType, cfg.APIConfig.AuthType)

			err = cfg.Validate()
			if tt.expected == nil {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, tt.expected.Objects, cfg.Objects)
				assert.Equal(t, tt.expected.DropManagedFields, cfg.DropManagedFields)
			}
		})
	}
}

func TestLoadConfigWatchSyncPeriod(t *testing.T) {
	enableInformerObserver(t)

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "watch_sync_period").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))
	require.NoError(t, cfg.Validate())

	assert.Equal(t, 6*time.Hour, cfg.WatchSyncPeriod)
}

func TestLoadConfigCacheSyncParallelism(t *testing.T) {
	enableInformerObserver(t)

	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	assert.Equal(t, 1, cfg.CacheSyncParallelism)

	sub, err := cm.Sub(component.NewIDWithName(metadata.Type, "cache_sync_parallelism").String())
	require.NoError(t, err)
	require.NoError(t, sub.Unmarshal(cfg))
	require.NoError(t, cfg.Validate())

	assert.Equal(t, 4, cfg.CacheSyncParallelism)
}

func TestValidate(t *testing.T) {
	tests := []struct {
		desc               string
		cfg                *Config
		expectedErr        string
		expectedInterval   time.Duration
		expectZeroInterval bool
		useInformer        bool
	}{
		{
			desc: "invalid mode",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: "invalid_mode",
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "invalid mode: invalid_mode",
		},
		{
			desc: "exclude watch type with pull mode",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.PullMode,
						ExcludeWatchType: []apiWatch.EventType{
							apiWatch.Deleted,
						},
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "the Exclude config can only be used with watch mode",
		},
		{
			desc: "default mode is set",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
					},
				},
				CacheSyncParallelism: 1,
			},
		},
		{
			desc: "default interval for pull mode",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.PullMode,
					},
				},
				CacheSyncParallelism: 1,
			},
		},
		{
			desc: "top-level interval is used when per-resource interval is unset",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Interval:  30 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.PullMode,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedInterval: 30 * time.Minute,
		},
		{
			desc: "per-resource interval takes precedence over top-level interval",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Interval:  30 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{
						Name:     "pods",
						Mode:     k8sinventory.PullMode,
						Interval: 5 * time.Minute,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedInterval: 5 * time.Minute,
		},
		{
			desc: "top-level interval has no effect on watch-mode objects",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Interval:  30 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{
						Name: "events",
						Mode: k8sinventory.WatchMode,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectZeroInterval: true,
		},
		{
			desc: "negative top-level interval is invalid",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Interval:  -1 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.PullMode,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "interval must not be negative",
		},
		{
			desc: "negative per-resource interval is invalid",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name:     "pods",
						Mode:     k8sinventory.PullMode,
						Interval: -1 * time.Minute,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "objects[*].interval must not be negative",
		},
		{
			desc: "initial delay with watch mode is invalid",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name:         "pods",
						Mode:         k8sinventory.WatchMode,
						InitialDelay: time.Minute,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "initial_delay can only be used with pull mode",
		},
		{
			desc: "negative initial delay is allowed",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name:         "pods",
						Mode:         k8sinventory.PullMode,
						InitialDelay: -time.Second,
					},
				},
				CacheSyncParallelism: 1,
			},
		},
		{
			desc: "initial delay equal to interval is invalid",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name:         "pods",
						Mode:         k8sinventory.PullMode,
						Interval:     10 * time.Minute,
						InitialDelay: 10 * time.Minute,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "initial_delay must be less than interval",
		},
		{
			desc: "initial delay greater than top-level interval is invalid",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Interval:  10 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{
						Name:         "pods",
						Mode:         k8sinventory.PullMode,
						InitialDelay: 11 * time.Minute,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "initial_delay must be less than interval",
		},
		{
			desc: "negative cache_sync_timeout is invalid when informer observer is enabled",
			cfg: &Config{
				APIConfig:        k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:        PropagateError,
				CacheSyncTimeout: -1 * time.Second,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.PullMode},
				},
				CacheSyncParallelism: 1,
			},
			useInformer: true,
			expectedErr: "cache_sync_timeout must be positive",
		},
		{
			desc: "watch_sync_period is valid when informer observer is enabled",
			cfg: &Config{
				APIConfig:       k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:       PropagateError,
				WatchSyncPeriod: 5 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
				CacheSyncParallelism: 1,
			},
			useInformer: true,
		},
		{
			desc: "watch_sync_period of zero is valid without informer observer",
			cfg: &Config{
				APIConfig:       k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:       PropagateError,
				WatchSyncPeriod: 0,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
				CacheSyncParallelism: 1,
			},
		},
		{
			desc: "watch_sync_period requires informer observer",
			cfg: &Config{
				APIConfig:       k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:       PropagateError,
				WatchSyncPeriod: 5 * time.Minute,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "watch_sync_period requires the receiver.k8sobjects.useInformerObserver feature gate",
		},
		{
			desc: "negative watch_sync_period is invalid",
			cfg: &Config{
				APIConfig:       k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:       PropagateError,
				WatchSyncPeriod: -1 * time.Second,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
				CacheSyncParallelism: 1,
			},
			useInformer: true,
			expectedErr: "watch_sync_period must not be negative",
		},
		{
			desc: "negative cache_sync_parallelism is invalid",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:            PropagateError,
				CacheSyncParallelism: -1,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
			},
			expectedErr: "cache_sync_parallelism must be at least 1",
		},
		{
			desc: "zero cache_sync_parallelism is invalid",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:            PropagateError,
				CacheSyncParallelism: 0,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
			},
			expectedErr: "cache_sync_parallelism must be at least 1",
		},
		{
			desc: "cache_sync_parallelism above one requires informer observer",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:            PropagateError,
				CacheSyncParallelism: 4,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
			},
			expectedErr: "cache_sync_parallelism requires the receiver.k8sobjects.useInformerObserver feature gate",
		},
		{
			desc: "cache_sync_parallelism above one is valid when informer observer is enabled",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:            PropagateError,
				CacheSyncParallelism: 4,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
			},
			useInformer: true,
		},
		{
			desc: "cache_sync_parallelism of one is valid without informer observer",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:            PropagateError,
				CacheSyncParallelism: 1,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
			},
		},
		{
			desc: "watch_sync_period below one second is invalid",
			cfg: &Config{
				APIConfig:       k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:       PropagateError,
				WatchSyncPeriod: 500 * time.Millisecond,
				Objects: []*K8sObjectsConfig{
					{Name: "pods", Mode: k8sinventory.WatchMode},
				},
				CacheSyncParallelism: 1,
			},
			useInformer: true,
			expectedErr: "watch_sync_period must be at least 1s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			if tt.useInformer {
				enableInformerObserver(t)
			}
			err := tt.cfg.Validate()
			if tt.expectedErr != "" {
				assert.EqualError(t, err, tt.expectedErr)
				return
			}
			assert.NoError(t, err)
			if tt.expectedInterval != 0 {
				assert.Equal(t, tt.expectedInterval, tt.cfg.Objects[0].Interval)
			}
			if tt.expectZeroInterval {
				assert.Zero(t, tt.cfg.Objects[0].Interval)
			}
		})
	}
}

func TestDeepCopy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		expected *K8sObjectsConfig
	}{
		{
			name: "deep copy",
			expected: &K8sObjectsConfig{
				Name:             "pods",
				Group:            "group",
				Namespaces:       []string{"default"},
				Mode:             k8sinventory.PullMode,
				FieldSelector:    "status.phase=Running",
				LabelSelector:    "environment in (production),tier in (frontend)",
				Interval:         time.Hour,
				InitialDelay:     10 * time.Minute,
				ResourceVersion:  "1",
				ExcludeWatchType: []apiWatch.EventType{apiWatch.Added},
				exclude:          map[apiWatch.EventType]bool{apiWatch.Added: true},
				gvr: &schema.GroupVersionResource{
					Group:    "group",
					Version:  "v1",
					Resource: "pods",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := tt.expected.DeepCopy()
			shallowCopy := tt.expected

			// Change all of the fields in the deep copy
			actual.Name = "changed"
			actual.Group = "changed"
			actual.Namespaces[0] = "changed"
			actual.Mode = k8sinventory.WatchMode
			actual.FieldSelector = "changed"
			actual.LabelSelector = "changed"
			actual.Interval = time.Minute
			actual.InitialDelay = time.Second
			actual.ResourceVersion = "changed"
			actual.ExcludeWatchType[0] = apiWatch.Deleted
			actual.exclude[apiWatch.Bookmark] = true
			actual.gvr.Group = "changed"
			actual.gvr.Version = "changed"
			actual.gvr.Resource = "changed"

			// Make sure changing the deep copy didn't change the original value
			assert.Equal(t, tt.expected, shallowCopy)
		})
	}
}

func TestCreateDefaultConfigIncludeInitialState(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	// Verify that IncludeInitialState defaults to nil/false
	assert.False(t, cfg.IncludeInitialState)
}

func TestConfigValidationIncludeInitialState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		desc        string
		cfg         *Config
		expectedErr string
	}{
		{
			desc: "include_initial_state true with watch mode is valid",
			cfg: &Config{
				APIConfig:           k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:           PropagateError,
				IncludeInitialState: true,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.WatchMode,
					},
				},
				CacheSyncParallelism: 1,
			},
		},
		{
			desc: "include_initial_state false with watch mode is valid",
			cfg: &Config{
				APIConfig:           k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:           PropagateError,
				IncludeInitialState: false,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.WatchMode,
					},
				},
				CacheSyncParallelism: 1,
			},
		},
		{
			desc: "include_initial_state true with pull mode is invalid",
			cfg: &Config{
				APIConfig:           k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode:           PropagateError,
				IncludeInitialState: true,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.PullMode,
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "include_initial_state can only be used with watch mode",
		},
		{
			desc: "include_initial_state nil with watch mode is valid (defaults to false)",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name: "pods",
						Mode: k8sinventory.WatchMode,
					},
				},
				CacheSyncParallelism: 1,
			},
		},
		{
			desc: "namespaces and exclude_namespaces both set is invalid",
			cfg: &Config{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
				ErrorMode: PropagateError,
				Objects: []*K8sObjectsConfig{
					{
						Name:       "pods",
						Mode:       k8sinventory.WatchMode,
						Namespaces: []string{"default"},
						ExcludeNamespaces: []strmatch.Config{{
							Regex: "namespace-to-ignore",
						}},
					},
				},
				CacheSyncParallelism: 1,
			},
			expectedErr: "namespaces and exclude_namespaces cannot both be set at the same time",
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.expectedErr != "" {
				assert.EqualError(t, err, tt.expectedErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestConfigValidationAPIRateLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		desc          string
		cfg           *Config
		expectedErr   string
		expectedQPS   float32
		expectedBurst int
	}{
		{
			desc: "negative api_qps is invalid",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount, KubeAPIQPS: -1, KubeAPIBurst: 10},
				ErrorMode:            PropagateError,
				Objects:              []*K8sObjectsConfig{{Name: "pods", Mode: k8sinventory.WatchMode}},
				CacheSyncParallelism: 1,
			},
			expectedErr: "kube_api_qps must be greater than 0",
		},
		{
			desc: "negative api_burst is invalid",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount, KubeAPIQPS: 5, KubeAPIBurst: -1},
				ErrorMode:            PropagateError,
				Objects:              []*K8sObjectsConfig{{Name: "pods", Mode: k8sinventory.WatchMode}},
				CacheSyncParallelism: 1,
			},
			expectedErr: "kube_api_burst must be greater than 0",
		},
		{
			desc: "custom api_qps and api_burst are valid",
			cfg: &Config{
				APIConfig:            k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount, KubeAPIQPS: 500, KubeAPIBurst: 1000},
				ErrorMode:            PropagateError,
				Objects:              []*K8sObjectsConfig{{Name: "pods", Mode: k8sinventory.WatchMode}},
				CacheSyncParallelism: 1,
			},
			expectedQPS:   500,
			expectedBurst: 1000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.expectedErr != "" {
				assert.EqualError(t, err, tt.expectedErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expectedQPS, tt.cfg.APIConfig.KubeAPIQPS)
			assert.Equal(t, tt.expectedBurst, tt.cfg.APIConfig.KubeAPIBurst)
		})
	}
}

func TestCreateDefaultConfigAPIRateLimit(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	assert.Equal(t, k8sconfig.DefaultKubeAPIQPS, cfg.APIConfig.KubeAPIQPS)
	assert.Equal(t, k8sconfig.DefaultKubeAPIBurst, cfg.APIConfig.KubeAPIBurst)
}

func TestGetValidObjectsDiscoveryErrors(t *testing.T) {
	t.Parallel()

	pods := []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods"}}}}
	groupErr := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("unavailable")}}

	tests := []struct {
		name        string
		disc        *failingDiscovery
		wantObjects []string
		wantErr     string
	}{
		{name: "server unreachable", disc: &failingDiscovery{err: errors.New("connection refused")}, wantErr: "connection refused"},
		{name: "one group unavailable", disc: &failingDiscovery{resources: pods, err: groupErr}, wantObjects: []string{"pods"}},
		{name: "group discovery failed without result", disc: &failingDiscovery{err: groupErr}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &Config{makeDiscoveryClient: func() (discovery.ServerResourcesInterface, error) { return tt.disc, nil }}
			objects, err := cfg.getValidObjects()
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.ElementsMatch(t, tt.wantObjects, slices.Collect(maps.Keys(objects)))
		})
	}
}
