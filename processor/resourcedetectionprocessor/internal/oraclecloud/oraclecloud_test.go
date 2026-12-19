// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build (!remove_all_resourcedetection_detectors || enable_detector_oraclecloud) && !omit_detector_oraclecloud

package oraclecloud

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/otel/attribute"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"

	rdpmetadata "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/metadata"
	ocimetadata "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/oraclecloud/internal/metadata"
)

const testSchemaURL = "https://opentelemetry.io/schemas/1.45.0"

type fakeDetector struct {
	schemaURL string
	attrs     []attribute.KeyValue
	err       error
}

func (f fakeDetector) Detect(context.Context) (*sdkresource.Resource, error) {
	return sdkresource.NewWithAttributes(f.schemaURL, f.attrs...), f.err
}

func withFakeDetector(t *testing.T, f fakeDetector) {
	t.Helper()

	orig := newResourceDetector
	newResourceDetector = func() sdkresource.Detector { return f }
	t.Cleanup(func() { newResourceDetector = orig })
}

func fullAttributes() []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("cloud.provider", "oracle_cloud"),
		attribute.String("cloud.platform", "oracle_cloud_oke"),
		attribute.String("cloud.region", "us-ashburn-1"),
		attribute.String("cloud.availability_zone", "AD-1"),
		attribute.String("host.id", "ocid1.instance.oc1..aaaaaaa"),
		attribute.String("host.name", "my-instance"),
		attribute.String("host.type", "VM.Standard.E4.Flex"),
		attribute.String("k8s.cluster.name", "my-oke-cluster"),
		attribute.String("oracle_cloud.realm", "oc1"),
	}
}

func fullWant() map[string]any {
	return map[string]any{
		"cloud.provider":          "oracle_cloud",
		"cloud.platform":          "oracle_cloud_oke",
		"cloud.region":            "us-ashburn-1",
		"cloud.availability_zone": "AD-1",
		"host.id":                 "ocid1.instance.oc1..aaaaaaa",
		"host.name":               "my-instance",
		"host.type":               "VM.Standard.E4.Flex",
		"k8s.cluster.name":        "my-oke-cluster",
		"oracle_cloud.realm":      "oc1",
	}
}

func computeAttributes() []attribute.KeyValue {
	attrs := fullAttributes()
	attrs[1] = attribute.String("cloud.platform", "oracle_cloud_compute")
	return append(attrs[:7], attrs[8])
}

func computeWant() map[string]any {
	want := fullWant()
	want["cloud.platform"] = "oracle_cloud_compute"
	delete(want, "k8s.cluster.name")
	return want
}

func TestNewDetector(t *testing.T) {
	withFakeDetector(t, fakeDetector{})

	d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), CreateDefaultConfig(), false)
	require.NoError(t, err)
	assert.NotNil(t, d)
}

func TestDetect_OK(t *testing.T) {
	tests := []struct {
		name  string
		attrs []attribute.KeyValue
		want  map[string]any
	}{
		{
			name:  "OKE",
			attrs: fullAttributes(),
			want:  fullWant(),
		},
		{
			name:  "Compute",
			attrs: computeAttributes(),
			want:  computeWant(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withFakeDetector(t, fakeDetector{schemaURL: testSchemaURL, attrs: tt.attrs})

			d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), CreateDefaultConfig(), false)
			require.NoError(t, err)

			res, schemaURL, err := d.Detect(t.Context())
			require.NoError(t, err)
			assert.Equal(t, testSchemaURL, schemaURL)
			assert.Equal(t, tt.want, res.Attributes().AsRaw())
		})
	}
}

func TestDetect_DisabledAttributeRemoved(t *testing.T) {
	withFakeDetector(t, fakeDetector{schemaURL: testSchemaURL, attrs: fullAttributes()})

	cfg := CreateDefaultConfig()
	cfg.ResourceAttributes.K8sClusterName.Enabled = false
	d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), cfg, false)
	require.NoError(t, err)

	res, schemaURL, err := d.Detect(t.Context())
	require.NoError(t, err)
	assert.Equal(t, testSchemaURL, schemaURL)

	want := fullWant()
	delete(want, "k8s.cluster.name")
	assert.Equal(t, want, res.Attributes().AsRaw())
}

func TestDetect_CloudResourceID(t *testing.T) {
	attrsWithoutHostID := make([]attribute.KeyValue, 0, len(fullAttributes())-1)
	for _, kv := range fullAttributes() {
		if kv.Key != attribute.Key("host.id") {
			attrsWithoutHostID = append(attrsWithoutHostID, kv)
		}
	}

	wantResourceIDOnly := fullWant()
	delete(wantResourceIDOnly, "host.id")
	wantResourceIDOnly["cloud.resource_id"] = "ocid1.instance.oc1..aaaaaaa"

	wantBoth := fullWant()
	wantBoth["cloud.resource_id"] = "ocid1.instance.oc1..aaaaaaa"

	wantWithoutHostID := fullWant()
	delete(wantWithoutHostID, "host.id")

	wantExistingResourceID := fullWant()
	wantExistingResourceID["cloud.resource_id"] = "upstream-resource-id"

	tests := []struct {
		name              string
		resourceIDEnabled bool
		hostIDEnabled     bool
		attrs             []attribute.KeyValue
		want              map[string]any
	}{
		{
			name:              "resource_id enabled and host.id disabled",
			resourceIDEnabled: true,
			attrs:             fullAttributes(),
			want:              wantResourceIDOnly,
		},
		{
			name:              "resource_id and host.id both enabled",
			resourceIDEnabled: true,
			hostIDEnabled:     true,
			attrs:             fullAttributes(),
			want:              wantBoth,
		},
		{
			name:              "resource_id enabled without host.id",
			resourceIDEnabled: true,
			hostIDEnabled:     true,
			attrs:             attrsWithoutHostID,
			want:              wantWithoutHostID,
		},
		{
			name:              "existing resource_id preserved",
			resourceIDEnabled: true,
			hostIDEnabled:     true,
			attrs: append(
				fullAttributes(),
				attribute.String("cloud.resource_id", "upstream-resource-id"),
			),
			want: wantExistingResourceID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withFakeDetector(t, fakeDetector{schemaURL: testSchemaURL, attrs: tt.attrs})

			cfg := CreateDefaultConfig()
			cfg.ResourceAttributes.CloudResourceID.Enabled = tt.resourceIDEnabled
			cfg.ResourceAttributes.HostID.Enabled = tt.hostIDEnabled
			d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), cfg, false)
			require.NoError(t, err)

			res, _, err := d.Detect(t.Context())
			require.NoError(t, err)
			assert.Equal(t, tt.want, res.Attributes().AsRaw())
		})
	}
}

func TestDetect_EmptyResult(t *testing.T) {
	tests := []struct {
		name                  string
		failOnMissingMetadata bool
	}{
		{name: "default"},
		{name: "fail_on_missing_metadata", failOnMissingMetadata: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withFakeDetector(t, fakeDetector{schemaURL: testSchemaURL})

			d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), CreateDefaultConfig(), tt.failOnMissingMetadata)
			require.NoError(t, err)

			res, schemaURL, err := d.Detect(t.Context())
			if tt.failOnMissingMetadata {
				require.EqualError(t, err, "oraclecloud metadata unavailable")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, 0, res.Attributes().Len())
			assert.Empty(t, schemaURL)
		})
	}
}

func TestDetect_AllAttributesDisabledFailOnMissingMetadata(t *testing.T) {
	withFakeDetector(t, fakeDetector{schemaURL: testSchemaURL, attrs: fullAttributes()})

	cfg := CreateDefaultConfig()
	cfg.ResourceAttributes = ocimetadata.ResourceAttributesConfig{}
	d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), cfg, true)
	require.NoError(t, err)

	res, _, err := d.Detect(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, res.Attributes().Len())
}

func TestDetect_Error(t *testing.T) {
	errBoom := errors.New("received unexpected status code 500")

	tests := []struct {
		name                  string
		failOnMissingMetadata bool
	}{
		{name: "default"},
		{name: "fail_on_missing_metadata", failOnMissingMetadata: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withFakeDetector(t, fakeDetector{schemaURL: testSchemaURL, err: errBoom})

			d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), CreateDefaultConfig(), tt.failOnMissingMetadata)
			require.NoError(t, err)

			res, schemaURL, err := d.Detect(t.Context())
			if tt.failOnMissingMetadata {
				require.ErrorIs(t, err, errBoom)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, 0, res.Attributes().Len())
			assert.Empty(t, schemaURL)
		})
	}
}

func TestDetect_PartialResult(t *testing.T) {
	withFakeDetector(t, fakeDetector{
		schemaURL: testSchemaURL,
		attrs: []attribute.KeyValue{
			attribute.String("cloud.provider", "oracle_cloud"),
			attribute.String("cloud.platform", "oracle_cloud_compute"),
			attribute.String("host.name", "my-instance"),
		},
		err: fmt.Errorf("%w: [host ID: not present in metadata]", sdkresource.ErrPartialResource),
	})

	cfg := CreateDefaultConfig()
	cfg.ResourceAttributes.CloudResourceID.Enabled = true
	d, err := NewDetector(processortest.NewNopSettings(rdpmetadata.Type), cfg, true)
	require.NoError(t, err)

	res, schemaURL, err := d.Detect(t.Context())
	require.NoError(t, err)
	assert.Equal(t, testSchemaURL, schemaURL)
	assert.Equal(t, map[string]any{
		"cloud.provider": "oracle_cloud",
		"cloud.platform": "oracle_cloud_compute",
		"host.name":      "my-instance",
	}, res.Attributes().AsRaw())
}
