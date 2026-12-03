// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build (!remove_all_resourcedetection_detectors || enable_detector_gcp) && !omit_detector_gcp

package gcp // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/gcp"

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/otel/attribute"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/gcp/internal/metadata"
)

const testSchemaURL = "https://opentelemetry.io/schemas/1.45.0"

type fakeSDKDetector struct {
	res *sdkresource.Resource
	err error
}

func (f *fakeSDKDetector) Detect(_ context.Context) (*sdkresource.Resource, error) {
	return f.res, f.err
}

type capturedOptions struct {
	gkeHostName    bool
	gkeHostType    bool
	labelKeyFilter func(string) bool
}

func withFakeDetector(t *testing.T, res *sdkresource.Resource, err error) *capturedOptions {
	t.Helper()
	captured := &capturedOptions{}
	orig := newResourceDetector
	newResourceDetector = func(gkeHostName, gkeHostType bool, labelKeyFilter func(string) bool) sdkresource.Detector {
		captured.gkeHostName = gkeHostName
		captured.gkeHostType = gkeHostType
		captured.labelKeyFilter = labelKeyFilter
		return &fakeSDKDetector{res: res, err: err}
	}
	t.Cleanup(func() { newResourceDetector = orig })
	return captured
}

func startFakeMetadataServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(func() {
		srv.Close()
		if tr, ok := http.DefaultTransport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	})
	t.Setenv("GCE_METADATA_HOST", srv.Listener.Addr().String())
}

func TestNewDetector(t *testing.T) {
	t.Run("default config", func(t *testing.T) {
		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
		require.NoError(t, err)
		require.NotNil(t, d)
	})

	t.Run("disabled GKE options and label filter", func(t *testing.T) {
		cfg := CreateDefaultConfig()
		cfg.ResourceAttributes.HostName.Enabled = false
		cfg.ResourceAttributes.HostType.Enabled = false
		cfg.Labels = []string{"^env$"}
		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
		require.NoError(t, err)
		require.NotNil(t, d)
	})
}

func TestDetect(t *testing.T) {
	for _, tc := range []struct {
		desc             string
		sdkResource      *sdkresource.Resource
		sdkErr           error
		cfgModifier      func(*Config)
		expectedResource map[string]any
	}{
		{
			desc: "zonal GKE cluster derives cloud.region from zone",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("k8s.cluster.name", "my-cluster"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("host.name", "my-gke-node-1234"),
				attribute.String("host.type", "e2-standard-4"),
			),
			expectedResource: map[string]any{
				"cloud.provider":          "gcp",
				"cloud.account.id":        "my-project",
				"cloud.platform":          "gcp_kubernetes_engine",
				"k8s.cluster.name":        "my-cluster",
				"cloud.availability_zone": "us-central1-c",
				"cloud.region":            "us-central1",
				"host.id":                 "1472385723456792345",
				"host.name":               "my-gke-node-1234",
				"host.type":               "e2-standard-4",
			},
		},
		{
			desc: "zonal GKE cluster with cloud.availability_zone disabled still derives cloud.region",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("cloud.availability_zone", "us-west4-ai2b"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.CloudAvailabilityZone.Enabled = false
			},
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
				"cloud.platform":   "gcp_kubernetes_engine",
				"cloud.region":     "us-west4",
			},
		},
		{
			desc: "zonal GKE cluster with cloud.platform disabled still derives cloud.region",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.CloudPlatform.Enabled = false
			},
			expectedResource: map[string]any{
				"cloud.provider":          "gcp",
				"cloud.account.id":        "my-project",
				"cloud.availability_zone": "us-central1-c",
				"cloud.region":            "us-central1",
			},
		},
		{
			desc: "zonal GKE cluster preserves SDK-provided cloud.region",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("cloud.region", "custom-region"),
			),
			expectedResource: map[string]any{
				"cloud.provider":          "gcp",
				"cloud.account.id":        "my-project",
				"cloud.platform":          "gcp_kubernetes_engine",
				"cloud.availability_zone": "us-central1-c",
				"cloud.region":            "custom-region",
			},
		},
		{
			desc: "zonal GKE cluster with cloud.region disabled drops derived region",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.CloudRegion.Enabled = false
			},
			expectedResource: map[string]any{
				"cloud.provider":          "gcp",
				"cloud.account.id":        "my-project",
				"cloud.platform":          "gcp_kubernetes_engine",
				"cloud.availability_zone": "us-central1-c",
			},
		},
		{
			desc: "regional GKE cluster",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("k8s.cluster.name", "my-cluster"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("host.name", "my-gke-node-1234"),
			),
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
				"cloud.platform":   "gcp_kubernetes_engine",
				"k8s.cluster.name": "my-cluster",
				"cloud.region":     "us-central1",
				"host.id":          "1472385723456792345",
				"host.name":        "my-gke-node-1234",
			},
		},
		{
			desc: "GCE instance with default resource attributes",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_compute_engine"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("host.name", "my-gce-instance"),
				attribute.String("host.type", "e2-standard-2"),
				attribute.String("gcp.gce.instance.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.hostname", "my-gce-instance.c.my-project.internal"),
				attribute.String("gcp.gce.instance_group_manager.name", "my-mig"),
				attribute.String("gcp.gce.instance_group_manager.zone", "us-central1-c"),
			),
			expectedResource: map[string]any{
				"cloud.provider":                      "gcp",
				"cloud.account.id":                    "my-project",
				"cloud.platform":                      "gcp_compute_engine",
				"cloud.region":                        "us-central1",
				"cloud.availability_zone":             "us-central1-c",
				"host.id":                             "1472385723456792345",
				"host.name":                           "my-gce-instance",
				"host.type":                           "e2-standard-2",
				"gcp.gce.instance_group_manager.name": "my-mig",
				"gcp.gce.instance_group_manager.zone": "us-central1-c",
			},
		},
		{
			desc: "GCE instance with optional attributes and dynamic labels",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_compute_engine"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("host.name", "my-gce-instance"),
				attribute.String("host.type", "e2-standard-2"),
				attribute.String("gcp.gce.instance.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.hostname", "my-gce-instance.c.my-project.internal"),
				attribute.String("gcp.gce.instance_group_manager.name", "my-mig"),
				attribute.String("gcp.gce.instance_group_manager.region", "us-central1"),
				attribute.String("gcp.gce.instance.labels.env", "prod"),
				attribute.String("gcp.gce.instance.labels.team", "obs"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.Labels = []string{"^env$", "^team$"}
				cfg.ResourceAttributes.GcpGceInstanceHostname.Enabled = true
				cfg.ResourceAttributes.GcpGceInstanceName.Enabled = true
			},
			expectedResource: map[string]any{
				"cloud.provider":                        "gcp",
				"cloud.account.id":                      "my-project",
				"cloud.platform":                        "gcp_compute_engine",
				"cloud.region":                          "us-central1",
				"cloud.availability_zone":               "us-central1-c",
				"host.id":                               "1472385723456792345",
				"host.name":                             "my-gce-instance",
				"host.type":                             "e2-standard-2",
				"gcp.gce.instance.name":                 "my-gce-instance",
				"gcp.gce.instance.hostname":             "my-gce-instance.c.my-project.internal",
				"gcp.gce.instance_group_manager.name":   "my-mig",
				"gcp.gce.instance_group_manager.region": "us-central1",
				"gcp.gce.instance.labels.env":           "prod",
				"gcp.gce.instance.labels.team":          "obs",
			},
		},
		{
			desc: "Cloud Run Service",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_cloud_run"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.resource_id", "//run.googleapis.com/projects/my-project/locations/us-central1/services/my-service"),
				attribute.String("faas.name", "my-service"),
				attribute.String("faas.version", "123456"),
				attribute.String("faas.instance", "1472385723456792345"),
			),
			expectedResource: map[string]any{
				"cloud.provider":    "gcp",
				"cloud.account.id":  "my-project",
				"cloud.platform":    "gcp_cloud_run",
				"cloud.region":      "us-central1",
				"cloud.resource_id": "//run.googleapis.com/projects/my-project/locations/us-central1/services/my-service",
				"faas.name":         "my-service",
				"faas.version":      "123456",
				"faas.instance":     "1472385723456792345",
			},
		},
		{
			desc: "Cloud Run Job",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_cloud_run"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.resource_id", "//run.googleapis.com/projects/my-project/locations/us-central1/jobs/my-job"),
				attribute.String("faas.name", "my-job"),
				attribute.String("faas.instance", "1472385723456792345"),
				attribute.String("gcp.cloud_run.job.execution", "my-job-ajg89"),
				attribute.Int("gcp.cloud_run.job.task_index", 0),
			),
			expectedResource: map[string]any{
				"cloud.provider":               "gcp",
				"cloud.account.id":             "my-project",
				"cloud.platform":               "gcp_cloud_run",
				"cloud.region":                 "us-central1",
				"cloud.resource_id":            "//run.googleapis.com/projects/my-project/locations/us-central1/jobs/my-job",
				"faas.name":                    "my-job",
				"faas.instance":                "1472385723456792345",
				"gcp.cloud_run.job.execution":  "my-job-ajg89",
				"gcp.cloud_run.job.task_index": int64(0),
			},
		},
		{
			desc: "Cloud Run Worker Pool",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_cloud_run"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.resource_id", "//run.googleapis.com/projects/my-project/locations/us-central1/workerPools/my-pool"),
				attribute.String("faas.name", "my-pool"),
				attribute.String("faas.version", "123456"),
				attribute.String("faas.instance", "1472385723456792345"),
			),
			expectedResource: map[string]any{
				"cloud.provider":    "gcp",
				"cloud.account.id":  "my-project",
				"cloud.platform":    "gcp_cloud_run",
				"cloud.region":      "us-central1",
				"cloud.resource_id": "//run.googleapis.com/projects/my-project/locations/us-central1/workerPools/my-pool",
				"faas.name":         "my-pool",
				"faas.version":      "123456",
				"faas.instance":     "1472385723456792345",
			},
		},
		{
			desc: "Cloud Run Instance",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_cloud_run"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.resource_id", "//run.googleapis.com/projects/my-project/locations/us-central1/instances/my-instance"),
				attribute.String("faas.name", "my-instance"),
				attribute.String("faas.instance", "1472385723456792345"),
			),
			expectedResource: map[string]any{
				"cloud.provider":    "gcp",
				"cloud.account.id":  "my-project",
				"cloud.platform":    "gcp_cloud_run",
				"cloud.region":      "us-central1",
				"cloud.resource_id": "//run.googleapis.com/projects/my-project/locations/us-central1/instances/my-instance",
				"faas.name":         "my-instance",
				"faas.instance":     "1472385723456792345",
			},
		},
		{
			desc: "Cloud Functions",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_cloud_functions"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.resource_id", "//cloudfunctions.googleapis.com/projects/my-project/locations/us-central1/functions/my-func"),
				attribute.String("faas.name", "my-func"),
				attribute.String("faas.version", "123456"),
				attribute.String("faas.instance", "1472385723456792345"),
			),
			expectedResource: map[string]any{
				"cloud.provider":    "gcp",
				"cloud.account.id":  "my-project",
				"cloud.platform":    "gcp_cloud_functions",
				"cloud.region":      "us-central1",
				"cloud.resource_id": "//cloudfunctions.googleapis.com/projects/my-project/locations/us-central1/functions/my-func",
				"faas.name":         "my-func",
				"faas.version":      "123456",
				"faas.instance":     "1472385723456792345",
			},
		},
		{
			desc: "App Engine",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_app_engine"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("faas.name", "my-service"),
				attribute.String("faas.version", "123456"),
				attribute.String("faas.instance", "1472385723456792345"),
			),
			expectedResource: map[string]any{
				"cloud.provider":          "gcp",
				"cloud.account.id":        "my-project",
				"cloud.platform":          "gcp_app_engine",
				"cloud.region":            "us-central1",
				"cloud.availability_zone": "us-central1-c",
				"faas.name":               "my-service",
				"faas.version":            "123456",
				"faas.instance":           "1472385723456792345",
			},
		},
		{
			desc: "Bare Metal Solution defaults to host.name with bmsHostID gate disabled",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.platform", "gcp_bare_metal_solution"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("cloud.region", "us-central1"),
			),
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
				"cloud.platform":   "gcp_bare_metal_solution",
				"cloud.region":     "us-central1",
				"host.name":        "1472385723456792345",
			},
		},
		{
			desc: "Bare Metal Solution with host.name disabled drops both host.name and host.id when gate disabled",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.platform", "gcp_bare_metal_solution"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("cloud.region", "us-central1"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.HostName.Enabled = false
			},
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
				"cloud.platform":   "gcp_bare_metal_solution",
				"cloud.region":     "us-central1",
			},
		},
		{
			desc: "Bare Metal Solution with host.id disabled still emits host.name when gate disabled",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.platform", "gcp_bare_metal_solution"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("cloud.region", "us-central1"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.HostID.Enabled = false
			},
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
				"cloud.platform":   "gcp_bare_metal_solution",
				"cloud.region":     "us-central1",
				"host.name":        "1472385723456792345",
			},
		},
		{
			desc: "Bare Metal Solution with cloud.platform disabled still rewrites host.id to host.name",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.platform", "gcp_bare_metal_solution"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("cloud.region", "us-central1"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.CloudPlatform.Enabled = false
			},
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
				"cloud.region":     "us-central1",
				"host.name":        "1472385723456792345",
			},
		},
		{
			desc: "Unknown Platform",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
			),
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
			},
		},
		{
			desc: "partial resource error keeps available attributes when fail_on_missing_metadata is false",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
			),
			sdkErr: fmt.Errorf("%w: failed to get host.type", sdkresource.ErrPartialResource),
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
			},
		},
		{
			desc: "cloud.resource_id can be disabled via config",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.platform", "gcp_cloud_run"),
				attribute.String("cloud.resource_id", "//run.googleapis.com/projects/my-project/locations/us-central1/services/my-service"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.CloudResourceID.Enabled = false
			},
			expectedResource: map[string]any{
				"cloud.provider": "gcp",
				"cloud.platform": "gcp_cloud_run",
			},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			withFakeDetector(t, tc.sdkResource, tc.sdkErr)

			cfg := CreateDefaultConfig()
			if tc.cfgModifier != nil {
				tc.cfgModifier(&cfg)
			}

			d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
			require.NoError(t, err)

			res, schema, err := d.Detect(t.Context())
			require.NoError(t, err)
			assert.Equal(t, testSchemaURL, schema)
			assert.Equal(t, tc.expectedResource, res.Attributes().AsRaw(), "Resource object returned is incorrect")
		})
	}
}

func TestDetectBareMetalSolutionGateEnabled(t *testing.T) {
	gate := metadata.ProcessorResourcedetectionGcpBmsHostIDFeatureGate
	original := gate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), true))
	t.Cleanup(func() { require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), original)) })

	bmsRes := sdkresource.NewWithAttributes(
		testSchemaURL,
		attribute.String("cloud.provider", "gcp"),
		attribute.String("cloud.platform", "gcp_bare_metal_solution"),
		attribute.String("cloud.account.id", "my-project"),
		attribute.String("host.id", "1472385723456792345"),
		attribute.String("cloud.region", "us-central1"),
	)

	t.Run("emits host.id by default", func(t *testing.T) {
		withFakeDetector(t, bmsRes, nil)

		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
		require.NoError(t, err)

		res, schema, err := d.Detect(t.Context())
		require.NoError(t, err)
		assert.Equal(t, testSchemaURL, schema)
		assert.Equal(t, map[string]any{
			"cloud.provider":   "gcp",
			"cloud.account.id": "my-project",
			"cloud.platform":   "gcp_bare_metal_solution",
			"cloud.region":     "us-central1",
			"host.id":          "1472385723456792345",
		}, res.Attributes().AsRaw())
	})

	t.Run("host.id disabled drops host.id without emitting host.name", func(t *testing.T) {
		withFakeDetector(t, bmsRes, nil)

		cfg := CreateDefaultConfig()
		cfg.ResourceAttributes.HostID.Enabled = false
		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
		require.NoError(t, err)

		res, schema, err := d.Detect(t.Context())
		require.NoError(t, err)
		assert.Equal(t, testSchemaURL, schema)
		assert.Equal(t, map[string]any{
			"cloud.provider":   "gcp",
			"cloud.account.id": "my-project",
			"cloud.platform":   "gcp_bare_metal_solution",
			"cloud.region":     "us-central1",
		}, res.Attributes().AsRaw())
	})
}

func TestDetectorOptionsWiring(t *testing.T) {
	t.Run("default config enables GKE host.name and host.type with no label filter", func(t *testing.T) {
		captured := withFakeDetector(t, sdkresource.Empty(), nil)
		_, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
		require.NoError(t, err)
		assert.True(t, captured.gkeHostName)
		assert.True(t, captured.gkeHostType)
		assert.Nil(t, captured.labelKeyFilter)
	})

	t.Run("disabling host.name and host.type disables GKE options", func(t *testing.T) {
		captured := withFakeDetector(t, sdkresource.Empty(), nil)
		cfg := CreateDefaultConfig()
		cfg.ResourceAttributes.HostName.Enabled = false
		cfg.ResourceAttributes.HostType.Enabled = false
		_, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
		require.NoError(t, err)
		assert.False(t, captured.gkeHostName)
		assert.False(t, captured.gkeHostType)
	})

	t.Run("configured labels pass matching regex filter to SDK", func(t *testing.T) {
		captured := withFakeDetector(t, sdkresource.Empty(), nil)
		cfg := CreateDefaultConfig()
		cfg.Labels = []string{"^env$", "^team_"}
		_, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
		require.NoError(t, err)
		require.NotNil(t, captured.labelKeyFilter)
		assert.True(t, captured.labelKeyFilter("env"))
		assert.True(t, captured.labelKeyFilter("team_obs"))
		assert.False(t, captured.labelKeyFilter("other"))
	})
}

func TestDetectFailOnMissingMetadata(t *testing.T) {
	for _, tc := range []struct {
		desc                  string
		sdkResource           *sdkresource.Resource
		sdkErr                error
		cfgModifier           func(*Config)
		failOnMissingMetadata bool
		expectErr             bool
		expectedResource      map[string]any
	}{
		{
			desc:                  "not on GCP with fail_on_missing_metadata false",
			sdkResource:           nil,
			failOnMissingMetadata: false,
			expectedResource:      map[string]any{},
		},
		{
			desc:                  "not on GCP with fail_on_missing_metadata true",
			sdkResource:           nil,
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc:                  "empty resource with fail_on_missing_metadata true",
			sdkResource:           sdkresource.Empty(),
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc:                  "hard error with fail_on_missing_metadata false",
			sdkErr:                context.DeadlineExceeded,
			failOnMissingMetadata: false,
			expectedResource:      map[string]any{},
		},
		{
			desc:                  "hard error with fail_on_missing_metadata true",
			sdkErr:                context.DeadlineExceeded,
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc: "unreachable metadata returning only cloud.provider with fail_on_missing_metadata true fails",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
			),
			sdkErr:                fmt.Errorf("%w: metadata 503", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc: "unreachable metadata returning only cloud.provider with fail_on_missing_metadata false keeps partial",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
			),
			sdkErr:                fmt.Errorf("%w: metadata 503", sdkresource.ErrPartialResource),
			failOnMissingMetadata: false,
			expectedResource: map[string]any{
				"cloud.provider": "gcp",
			},
		},
		{
			desc: "GKE missing fallible host.type with fail_on_missing_metadata true keeps partial attributes",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("k8s.cluster.name", "my-cluster"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("host.name", "my-gke-node"),
			),
			sdkErr:                fmt.Errorf("%w: compute instances.get returned 403", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectedResource: map[string]any{
				"cloud.provider":   "gcp",
				"cloud.account.id": "my-project",
				"cloud.platform":   "gcp_kubernetes_engine",
				"k8s.cluster.name": "my-cluster",
				"cloud.region":     "us-central1",
				"host.id":          "1472385723456792345",
				"host.name":        "my-gke-node",
			},
		},
		{
			desc: "GKE missing fallible host.name under Workload Identity with fail_on_missing_metadata true keeps partial attributes",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("k8s.cluster.name", "my-cluster"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("host.id", "1472385723456792345"),
			),
			sdkErr:                fmt.Errorf("%w: instance/name not found", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectedResource: map[string]any{
				"cloud.provider":          "gcp",
				"cloud.account.id":        "my-project",
				"cloud.platform":          "gcp_kubernetes_engine",
				"k8s.cluster.name":        "my-cluster",
				"cloud.availability_zone": "us-central1-c",
				"cloud.region":            "us-central1",
				"host.id":                 "1472385723456792345",
			},
		},
		{
			desc: "GKE missing required k8s.cluster.name with fail_on_missing_metadata true fails",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("host.id", "1472385723456792345"),
			),
			sdkErr:                fmt.Errorf("%w: cluster-name 503", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc: "GKE with fallible host.name and host.type disabled fails on partial error",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_kubernetes_engine"),
				attribute.String("k8s.cluster.name", "my-cluster"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("host.id", "1472385723456792345"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes.HostName.Enabled = false
				cfg.ResourceAttributes.HostType.Enabled = false
			},
			sdkErr:                fmt.Errorf("%w: unexpected partial error", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc: "GCE with labels configured tolerates Compute API partial error when core attrs present",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_compute_engine"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("host.type", "e2-standard-2"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("host.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.hostname", "my-gce-instance.c.my-project.internal"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.Labels = []string{"^env$"}
			},
			sdkErr:                fmt.Errorf("%w: compute instances.get returned 403", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectedResource: map[string]any{
				"cloud.provider":          "gcp",
				"cloud.account.id":        "my-project",
				"cloud.platform":          "gcp_compute_engine",
				"cloud.availability_zone": "us-central1-c",
				"cloud.region":            "us-central1",
				"host.type":               "e2-standard-2",
				"host.id":                 "1472385723456792345",
				"host.name":               "my-gce-instance",
			},
		},
		{
			desc: "GCE without labels configured fails on partial error",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_compute_engine"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("host.type", "e2-standard-2"),
				attribute.String("host.id", "1472385723456792345"),
				attribute.String("host.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.hostname", "my-gce-instance.c.my-project.internal"),
			),
			sdkErr:                fmt.Errorf("%w: created-by 503", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc: "GCE with labels configured fails when required attribute is missing",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_compute_engine"),
				attribute.String("cloud.availability_zone", "us-central1-c"),
				attribute.String("cloud.region", "us-central1"),
				attribute.String("host.type", "e2-standard-2"),
				attribute.String("host.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.name", "my-gce-instance"),
				attribute.String("gcp.gce.instance.hostname", "my-gce-instance.c.my-project.internal"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.Labels = []string{"^env$"}
			},
			sdkErr:                fmt.Errorf("%w: instance/id 503", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc: "Cloud Run partial error fails with fail_on_missing_metadata true",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
				attribute.String("cloud.platform", "gcp_cloud_run"),
				attribute.String("faas.name", "my-service"),
			),
			sdkErr:                fmt.Errorf("%w: instance/region 503", sdkresource.ErrPartialResource),
			failOnMissingMetadata: true,
			expectErr:             true,
		},
		{
			desc: "all resource attributes disabled with fail_on_missing_metadata true succeeds with empty resource",
			sdkResource: sdkresource.NewWithAttributes(
				testSchemaURL,
				attribute.String("cloud.provider", "gcp"),
				attribute.String("cloud.account.id", "my-project"),
			),
			cfgModifier: func(cfg *Config) {
				cfg.ResourceAttributes = metadata.ResourceAttributesConfig{}
			},
			failOnMissingMetadata: true,
			expectedResource:      map[string]any{},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			withFakeDetector(t, tc.sdkResource, tc.sdkErr)
			cfg := CreateDefaultConfig()
			if tc.cfgModifier != nil {
				tc.cfgModifier(&cfg)
			}
			d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, tc.failOnMissingMetadata)
			require.NoError(t, err)

			res, schema, err := d.Detect(t.Context())
			if tc.expectErr {
				assert.Error(t, err)
				assert.Empty(t, schema)
				assert.Equal(t, 0, res.Attributes().Len())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.expectedResource, res.Attributes().AsRaw())
		})
	}
}

func TestDetectRealSDK_GCE(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("BMS_PROJECT_ID", "")
	t.Setenv("BMS_LOCATION", "")
	t.Setenv("BMS_REGION", "")
	t.Setenv("BMS_INSTANCE_ID", "")

	responses := map[string]string{
		"/computeMetadata/v1/project/project-id":             "test-project",
		"/computeMetadata/v1/instance/machine-type":          "projects/123456789/machineTypes/e2-standard-2",
		"/computeMetadata/v1/instance/id":                    "9876543210",
		"/computeMetadata/v1/instance/name":                  "test-instance",
		"/computeMetadata/v1/instance/hostname":              "test-instance.c.test-project.internal",
		"/computeMetadata/v1/instance/zone":                  "projects/123456789/zones/us-central1-b",
		"/computeMetadata/v1/instance/attributes/created-by": "projects/123456789/zones/us-central1-b/instanceGroupManagers/test-mig",
	}
	startFakeMetadataServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if v, ok := responses[r.URL.Path]; ok {
			_, _ = w.Write([]byte(v))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), true)
	require.NoError(t, err)

	res, schemaURL, err := d.Detect(t.Context())
	require.NoError(t, err)
	assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
	assert.Equal(t, map[string]any{
		"cloud.provider":                      "gcp",
		"cloud.account.id":                    "test-project",
		"cloud.platform":                      "gcp_compute_engine",
		"cloud.region":                        "us-central1",
		"cloud.availability_zone":             "us-central1-b",
		"host.id":                             "9876543210",
		"host.name":                           "test-instance",
		"host.type":                           "e2-standard-2",
		"gcp.gce.instance_group_manager.name": "test-mig",
		"gcp.gce.instance_group_manager.zone": "us-central1-b",
	}, res.Attributes().AsRaw())
}

func TestDetectRealSDK_ZonalGKE(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("BMS_PROJECT_ID", "")
	t.Setenv("BMS_LOCATION", "")
	t.Setenv("BMS_REGION", "")
	t.Setenv("BMS_INSTANCE_ID", "")

	responses := map[string]string{
		"/computeMetadata/v1/project/project-id":                   "test-project",
		"/computeMetadata/v1/instance/attributes/cluster-name":     "test-cluster",
		"/computeMetadata/v1/instance/attributes/cluster-location": "us-central1-c",
		"/computeMetadata/v1/instance/id":                          "9876543210",
		"/computeMetadata/v1/instance/name":                        "gke-node-1",
	}
	startFakeMetadataServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if v, ok := responses[r.URL.Path]; ok {
			_, _ = w.Write([]byte(v))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})

	cfg := CreateDefaultConfig()
	cfg.ResourceAttributes.HostType.Enabled = false
	d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, true)
	require.NoError(t, err)

	res, schemaURL, err := d.Detect(t.Context())
	require.NoError(t, err)
	assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
	assert.Equal(t, map[string]any{
		"cloud.provider":          "gcp",
		"cloud.account.id":        "test-project",
		"cloud.platform":          "gcp_kubernetes_engine",
		"k8s.cluster.name":        "test-cluster",
		"cloud.availability_zone": "us-central1-c",
		"cloud.region":            "us-central1",
		"host.id":                 "9876543210",
		"host.name":               "gke-node-1",
	}, res.Attributes().AsRaw())
}

func TestDetectRealSDK_MetadataServer503FailOnMissingMetadata(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("BMS_PROJECT_ID", "")
	t.Setenv("BMS_LOCATION", "")
	t.Setenv("BMS_REGION", "")
	t.Setenv("BMS_INSTANCE_ID", "")

	startFakeMetadataServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})

	d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), true)
	require.NoError(t, err)

	res, schemaURL, err := d.Detect(t.Context())
	require.Error(t, err)
	assert.Empty(t, schemaURL)
	assert.Equal(t, 0, res.Attributes().Len())
}

func TestDetectRealSDK_BMS(t *testing.T) {
	t.Setenv("BMS_PROJECT_ID", "bms-project")
	t.Setenv("BMS_LOCATION", "us-central1")
	t.Setenv("BMS_INSTANCE_ID", "bms-inst-1")

	t.Run("gate disabled emits host.name", func(t *testing.T) {
		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), true)
		require.NoError(t, err)

		res, schemaURL, err := d.Detect(t.Context())
		require.NoError(t, err)
		assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
		assert.Equal(t, map[string]any{
			"cloud.provider":   "gcp",
			"cloud.platform":   "gcp_bare_metal_solution",
			"cloud.account.id": "bms-project",
			"cloud.region":     "us-central1",
			"host.name":        "bms-inst-1",
		}, res.Attributes().AsRaw())
	})

	t.Run("gate enabled emits host.id", func(t *testing.T) {
		gate := metadata.ProcessorResourcedetectionGcpBmsHostIDFeatureGate
		original := gate.IsEnabled()
		require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), true))
		t.Cleanup(func() { require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), original)) })

		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), true)
		require.NoError(t, err)

		res, schemaURL, err := d.Detect(t.Context())
		require.NoError(t, err)
		assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
		assert.Equal(t, map[string]any{
			"cloud.provider":   "gcp",
			"cloud.platform":   "gcp_bare_metal_solution",
			"cloud.account.id": "bms-project",
			"cloud.region":     "us-central1",
			"host.id":          "bms-inst-1",
		}, res.Attributes().AsRaw())
	})
}

func TestCompileLabelRegexes(t *testing.T) {
	tests := []struct {
		name        string
		labels      []string
		expectError bool
	}{
		{
			name:        "valid regexes",
			labels:      []string{"^tag1$", "^env_"},
			expectError: false,
		},
		{
			name:        "empty labels",
			labels:      []string{},
			expectError: false,
		},
		{
			name:        "invalid regex in config",
			labels:      []string{"[invalid"},
			expectError: true,
		},
		{
			name:        "invalid regex among valid ones",
			labels:      []string{"^valid$", "[also-invalid", "^another-valid$"},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{Labels: tt.labels}
			regexes, err := compileLabelRegexes(cfg)
			if tt.expectError {
				assert.Error(t, err)
				assert.Nil(t, regexes)
				_, detErr := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
				assert.Error(t, detErr)
			} else {
				assert.NoError(t, err)
				assert.Len(t, regexes, len(tt.labels))
			}
		})
	}
}

func TestDetectContextErrorIsWrapped(t *testing.T) {
	sentinel := errors.New("boom")
	withFakeDetector(t, nil, sentinel)
	d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), true)
	require.NoError(t, err)

	_, _, err = d.Detect(t.Context())
	require.ErrorIs(t, err, sentinel)
}
