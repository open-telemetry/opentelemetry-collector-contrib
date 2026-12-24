// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build (!remove_all_resourcedetection_detectors || enable_detector_aws_eks) && !omit_detector_aws_eks

package eks

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig/k8sconfigtypes"
	apiprovider "github.com/open-telemetry/opentelemetry-collector-contrib/internal/metadataproviders/aws/eks"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/aws/eks/internal/metadata"
)

type mockIMDSProvider struct {
	meta        imds.InstanceIdentityDocument
	hostname    string
	hostnameErr error
	err         error
}

func (m *mockIMDSProvider) Get(_ context.Context) (imds.InstanceIdentityDocument, error) {
	return m.meta, m.err
}

func (m *mockIMDSProvider) Hostname(_ context.Context) (string, error) {
	if m.hostnameErr != nil {
		return "", m.hostnameErr
	}
	return m.hostname, m.err
}

func (m *mockIMDSProvider) InstanceID(_ context.Context) (string, error) {
	return m.meta.InstanceID, m.err
}

func (m *mockIMDSProvider) Tags(_ context.Context) ([]string, error) {
	return nil, m.err
}

func (m *mockIMDSProvider) Tag(_ context.Context, _ string) (string, error) {
	return "", m.err
}

type mockAPIProvider struct {
	clusterVersion    string
	clusterVersionErr error
	oidcIssuer        string
	oidcIssuerErr     error
	k8sMeta           apiprovider.InstanceMetadata
	k8sErr            error
	apiMeta           apiprovider.InstanceMetadata
	apiErr            error
	nodeName          string
}

func (m *mockAPIProvider) ClusterVersion() (string, error) {
	return m.clusterVersion, m.clusterVersionErr
}

func (m *mockAPIProvider) OIDCIssuer(_ context.Context) (string, error) {
	return m.oidcIssuer, m.oidcIssuerErr
}

func (m *mockAPIProvider) GetK8sInstanceMetadata(_ context.Context) (apiprovider.InstanceMetadata, error) {
	if m.nodeName == "" {
		return apiprovider.InstanceMetadata{}, errors.New("can't get K8s Instance Metadata; node name is empty")
	}
	return m.k8sMeta, m.k8sErr
}

func (m *mockAPIProvider) GetInstanceMetadata(ctx context.Context) (apiprovider.InstanceMetadata, error) {
	if m.apiMeta.Region == "" || m.apiMeta.InstanceID == "" {
		k8sMeta, err := m.GetK8sInstanceMetadata(ctx)
		if err != nil {
			return apiprovider.InstanceMetadata{}, err
		}
		m.apiMeta = apiprovider.InstanceMetadata{
			AvailabilityZone: k8sMeta.AvailabilityZone,
			Region:           k8sMeta.Region,
			InstanceID:       k8sMeta.InstanceID,
		}
	}
	return m.apiMeta, m.apiErr
}

func (m *mockAPIProvider) SetRegionInstanceID(region, instanceID string) {
	m.apiMeta.Region = region
	m.apiMeta.InstanceID = instanceID
}

func TestIsEKS(t *testing.T) {
	tests := []struct {
		name              string
		k8sHostEnvVar     string
		irsaTokenFile     string
		podIdentityFile   string
		oidcIssuer        string
		oidcIssuerErr     error
		clusterVersion    string
		clusterVersionErr error
		isEKS             bool
		err               string
	}{
		{
			name:          "Not K8s Cluster",
			k8sHostEnvVar: "",
			isEKS:         false,
		},
		{
			name:          "IRSA Token Path",
			k8sHostEnvVar: "1",
			irsaTokenFile: "/var/run/secrets/eks.amazonaws.com/serviceaccount/token",
			isEKS:         true,
		},
		{
			name:            "Pod Identity Token Path",
			k8sHostEnvVar:   "1",
			podIdentityFile: "/var/run/secrets/eks-pod-identity/serviceaccount/token",
			isEKS:           true,
		},
		{
			name:          "OIDC Issuer EKS",
			k8sHostEnvVar: "1",
			oidcIssuer:    "https://oidc.eks.us-west-2.amazonaws.com/id/EXAMPLED539D4633E53DE1B716D3041E",
			isEKS:         true,
		},
		{
			name:           "OIDC Issuer Error Falls Through",
			k8sHostEnvVar:  "1",
			oidcIssuerErr:  errors.New("fail"),
			clusterVersion: "v1.32.3-eks-d0fe756",
			isEKS:          true,
		},
		{
			name:              "ClusterVersion Error",
			k8sHostEnvVar:     "1",
			clusterVersionErr: errors.New("fail"),
			isEKS:             false,
			err:               "isEks() error retrieving cluster version:",
		},
		{
			name:           "ClusterVersion Not EKS",
			k8sHostEnvVar:  "1",
			clusterVersion: "v1.25.0",
			isEKS:          false,
		},
		{
			name:           "ClusterVersion EKS",
			k8sHostEnvVar:  "1",
			clusterVersion: "v1.32.3-eks-d0fe756",
			isEKS:          true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(kubernetesServiceHostEnvVar, tt.k8sHostEnvVar)
			t.Setenv(awsWebIdentityTokenFileEnvVar, tt.irsaTokenFile)
			t.Setenv(awsContainerAuthTokenFileEnvVar, tt.podIdentityFile)

			d := &detector{
				apiProvider: &mockAPIProvider{
					clusterVersion:    tt.clusterVersion,
					clusterVersionErr: tt.clusterVersionErr,
					oidcIssuer:        tt.oidcIssuer,
					oidcIssuerErr:     tt.oidcIssuerErr,
				},
			}
			isEKS, err := d.isEKS(t.Context())
			if tt.err != "" {
				assert.Error(t, err)
				assert.ErrorContains(t, err, tt.err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.isEKS, isEKS)
		})
	}
}

func TestDetectFromIMDS(t *testing.T) {
	tests := []struct {
		name                  string
		imdsMeta              imds.InstanceIdentityDocument
		apiMeta               apiprovider.InstanceMetadata
		hostname              string
		hostnameErr           error
		apiErr                error
		imdsErr               error
		failOnMissingMetadata bool
		expectedError         bool
		errMsg                string
		expectedOutput        map[string]any
	}{
		{
			name: "Success",
			imdsMeta: imds.InstanceIdentityDocument{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
			},
			apiMeta: apiprovider.InstanceMetadata{
				ClusterName: "cluster",
			},
			hostname:      "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			expectedError: false,
			expectedOutput: map[string]any{
				"k8s.cluster.name": "cluster",
				"host.id":          "i-123",
				"host.name":        "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			},
		},
		{
			name:                  "IMDS Failure - fail_on_missing_metadata",
			imdsMeta:              imds.InstanceIdentityDocument{},
			apiMeta:               apiprovider.InstanceMetadata{},
			hostname:              "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			imdsErr:               errors.New("fail"),
			failOnMissingMetadata: true,
			expectedError:         true,
		},
		{
			// Default config: a detector must not report success and failure at once, so
			// the error is swallowed and only what was gathered is returned.
			name:          "IMDS Failure - suppressed",
			imdsMeta:      imds.InstanceIdentityDocument{},
			apiMeta:       apiprovider.InstanceMetadata{},
			hostname:      "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			imdsErr:       errors.New("fail"),
			expectedError: false,
		},
		{
			name: "Hostname Failure - fail_on_missing_metadata",
			imdsMeta: imds.InstanceIdentityDocument{
				InstanceID: "i-123",
				Region:     "us-west-2",
			},
			hostnameErr:           errors.New("fail"),
			failOnMissingMetadata: true,
			expectedError:         true,
			errMsg:                "fail",
		},
		{
			name: "Hostname Failure - suppressed",
			imdsMeta: imds.InstanceIdentityDocument{
				InstanceID: "i-123",
				Region:     "us-west-2",
			},
			hostnameErr:   errors.New("fail"),
			expectedError: false,
			expectedOutput: map[string]any{
				"host.id": "i-123",
			},
		},
		{
			name: "API Failure - Partial Result",
			imdsMeta: imds.InstanceIdentityDocument{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
			},
			apiMeta: apiprovider.InstanceMetadata{
				ClusterName: "cluster",
			},
			hostname:      "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			apiErr:        errors.New("fail"),
			expectedError: false,
			expectedOutput: map[string]any{
				"host.id":   "i-123",
				"host.name": "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			},
		},
		{
			name: "API Failure - fail_on_missing_metadata",
			imdsMeta: imds.InstanceIdentityDocument{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
			},
			apiMeta: apiprovider.InstanceMetadata{
				ClusterName: "cluster",
			},
			hostname:              "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			apiErr:                errors.New("fail"),
			failOnMissingMetadata: true,
			expectedError:         true,
		},
		{
			name: "API Failure - Missing Region/InstanceID",
			imdsMeta: imds.InstanceIdentityDocument{
				AvailabilityZone: "us-west-2a",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
			},
			apiMeta: apiprovider.InstanceMetadata{
				ClusterName: "cluster",
			},
			hostname:      "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			expectedError: false,
			expectedOutput: map[string]any{
				"host.id":   "",
				"host.name": "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			},
		},
		{
			name: "API Failure - Missing Region/InstanceID - fail_on_missing_metadata",
			imdsMeta: imds.InstanceIdentityDocument{
				AvailabilityZone: "us-west-2a",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
			},
			apiMeta: apiprovider.InstanceMetadata{
				ClusterName: "cluster",
			},
			hostname:              "hostname.ip-192-168-1-1.us-west-2.compute.internal",
			failOnMissingMetadata: true,
			expectedError:         true,
			errMsg:                "can't get K8s Instance Metadata; node name is empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &detector{
				logger:       zaptest.NewLogger(t),
				imdsProvider: &mockIMDSProvider{meta: tt.imdsMeta, hostname: tt.hostname, hostnameErr: tt.hostnameErr, err: tt.imdsErr},
				apiProvider:  &mockAPIProvider{apiMeta: tt.apiMeta, apiErr: tt.apiErr},
				rb: metadata.NewResourceBuilder(metadata.ResourceAttributesConfig{
					K8sClusterName: metadata.ResourceAttributeConfig{Enabled: true},
					HostName:       metadata.ResourceAttributeConfig{Enabled: true},
					HostID:         metadata.ResourceAttributeConfig{Enabled: true},
				}),
				ra:                    metadata.ResourceAttributesConfig{K8sClusterName: metadata.ResourceAttributeConfig{Enabled: true}},
				failOnMissingMetadata: tt.failOnMissingMetadata,
			}
			res, schema, err := d.detectFromIMDS(t.Context())
			if tt.expectedError {
				require.Error(t, err)
				if tt.errMsg != "" {
					assert.ErrorContains(t, err, tt.errMsg)
				}
				assert.Empty(t, schema)
				assert.Equal(t, 0, res.Attributes().Len())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, schema, "https://opentelemetry.io/schemas/")
			if len(tt.expectedOutput) > 0 {
				assert.Equal(t, tt.expectedOutput, res.Attributes().AsRaw())
			} else {
				assert.Equal(t, 0, res.Attributes().Len())
			}
		})
	}
}

func TestDetectFromAPI(t *testing.T) {
	tests := []struct {
		name                  string
		nodeName              string
		k8sMeta               apiprovider.InstanceMetadata
		apiMeta               apiprovider.InstanceMetadata
		k8sErr                error
		apiErr                error
		failOnMissingMetadata bool
		expectedError         bool
		expectedOutput        map[string]any
	}{
		{
			name:     "Success",
			nodeName: "i-123",
			k8sMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
			},
			apiMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
				ClusterName:      "cluster",
				Hostname:         "i-123",
			},
			expectedOutput: map[string]any{
				"k8s.cluster.name": "cluster",
				"host.id":          "i-123",
				"host.name":        "i-123",
			},
		},
		{
			name:     "K8s Metadata Error",
			nodeName: "i-123",
			k8sMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
			},
			apiMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
				ClusterName:      "cluster",
			},
			k8sErr:                errors.New("fail"),
			failOnMissingMetadata: true,
			expectedError:         true,
		},
		{
			name:     "K8s Metadata Error - suppressed",
			nodeName: "i-123",
			k8sMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
			},
			apiMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
				ClusterName:      "cluster",
			},
			k8sErr:        errors.New("fail"),
			expectedError: false,
		},
		{
			name:     "API Metadata Error - fail_on_missing_metadata",
			nodeName: "i-123",
			k8sMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
			},
			apiMeta:               apiprovider.InstanceMetadata{},
			apiErr:                errors.New("fail"),
			failOnMissingMetadata: true,
			expectedError:         true,
		},
		{
			name:     "API Metadata Error - Partial Result K8s Metadata",
			nodeName: "i-123",
			k8sMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
			},
			apiMeta:       apiprovider.InstanceMetadata{},
			apiErr:        errors.New("fail"),
			expectedError: false,
			expectedOutput: map[string]any{
				"host.id": "i-123",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &detector{
				logger: zaptest.NewLogger(t),
				apiProvider: &mockAPIProvider{
					k8sMeta:  tt.k8sMeta,
					apiMeta:  tt.apiMeta,
					k8sErr:   tt.k8sErr,
					apiErr:   tt.apiErr,
					nodeName: tt.nodeName,
				},
				rb: metadata.NewResourceBuilder(metadata.ResourceAttributesConfig{
					K8sClusterName: metadata.ResourceAttributeConfig{Enabled: true},
					HostName:       metadata.ResourceAttributeConfig{Enabled: true},
					HostID:         metadata.ResourceAttributeConfig{Enabled: true},
				}),
				failOnMissingMetadata: tt.failOnMissingMetadata,
			}
			res, schema, err := d.detectFromAPI(t.Context())
			if tt.expectedError {
				require.Error(t, err)
				assert.Empty(t, schema)
				assert.Equal(t, 0, res.Attributes().Len())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, schema, "https://opentelemetry.io/schemas/")
			if len(tt.expectedOutput) > 0 {
				assert.Equal(t, tt.expectedOutput, res.Attributes().AsRaw())
			} else {
				assert.Equal(t, 0, res.Attributes().Len())
			}
		})
	}
}

type mockDetectorUtils struct {
	cfg            Config
	logger         *zap.Logger
	imdsAccessible bool
	awsConfigErr   error
}

func (m *mockDetectorUtils) isIMDSAccessible(_ context.Context) bool {
	return m.imdsAccessible
}

func (m *mockDetectorUtils) getAWSConfig(context.Context, bool) (aws.Config, error) {
	return aws.Config{}, m.awsConfigErr
}

func TestDetect(t *testing.T) {
	// Minimal config for detector
	cfg := Config{
		ResourceAttributes: metadata.ResourceAttributesConfig{
			K8sClusterName: metadata.ResourceAttributeConfig{Enabled: true},
			HostName:       metadata.ResourceAttributeConfig{Enabled: true},
			HostID:         metadata.ResourceAttributeConfig{Enabled: true},
		},
	}
	t.Setenv(kubernetesServiceHostEnvVar, "1")

	set := processor.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zaptest.NewLogger(t),
		},
	}

	det := &detector{
		cfg:    cfg,
		logger: set.Logger,
		apiProvider: &mockAPIProvider{
			clusterVersion: "v1.32.3-eks-d0fe756",
			nodeName:       "i-123",
			apiMeta: apiprovider.InstanceMetadata{
				ClusterName:      "cluster",
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
				Hostname:         "i-123",
			},
			k8sMeta: apiprovider.InstanceMetadata{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
			},
		},
		imdsProvider: &mockIMDSProvider{
			meta: imds.InstanceIdentityDocument{
				InstanceID:       "i-123",
				AvailabilityZone: "us-west-2a",
				Region:           "us-west-2",
				AccountID:        "acc",
				ImageID:          "ami-123",
				InstanceType:     "t3.medium",
			},
			hostname: "i-123",
		},
		ra: cfg.ResourceAttributes,
		rb: metadata.NewResourceBuilder(cfg.ResourceAttributes),
	}

	tests := []struct {
		name           string
		imdsAccessible bool
		expectedOutput map[string]any
	}{
		{
			name:           "Detect from API",
			imdsAccessible: false,
			expectedOutput: map[string]any{
				"k8s.cluster.name": "cluster",
				"host.id":          "i-123",
				"host.name":        "i-123",
			},
		},
		{
			name:           "Detect from IMDS",
			imdsAccessible: true,
			expectedOutput: map[string]any{
				"k8s.cluster.name": "cluster",
				"host.id":          "i-123",
				"host.name":        "i-123",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			det.utils = &mockDetectorUtils{
				cfg:            cfg,
				logger:         set.Logger,
				imdsAccessible: tt.imdsAccessible,
			}
			res, schema, err := det.Detect(t.Context())
			assert.NoError(t, err)
			assert.Contains(t, schema, "https://opentelemetry.io/schemas/")
			assert.Equal(t, tt.expectedOutput, res.Attributes().AsRaw())
		})
	}
}

func TestDetectFailOnMissingMetadata(t *testing.T) {
	cfg := Config{
		ResourceAttributes: metadata.DefaultResourceAttributesConfig(),
	}
	isEKSErr := errors.New("cluster version unavailable")

	set := processor.Settings{
		TelemetrySettings: component.TelemetrySettings{
			Logger: zaptest.NewLogger(t),
		},
	}

	det := &detector{
		cfg:    cfg,
		logger: set.Logger,
		// apiProvider returns an error from ClusterVersion, causing isEKS() to fail.
		// KUBERNETES_SERVICE_HOST must be set so isEKS() reaches ClusterVersion().
		apiProvider: &mockAPIProvider{
			clusterVersionErr: isEKSErr,
			oidcIssuerErr:     errors.New("no oidc"),
		},
		imdsProvider: &mockIMDSProvider{},
		ra:           cfg.ResourceAttributes,
		rb:           metadata.NewResourceBuilder(cfg.ResourceAttributes),
		utils: &mockDetectorUtils{
			cfg:    cfg,
			logger: set.Logger,
		},
	}

	t.Setenv(kubernetesServiceHostEnvVar, "1")

	t.Run("err != nil and FailOnMissingMetadata=false suppresses error", func(t *testing.T) {
		res, schema, err := det.Detect(t.Context())
		assert.NoError(t, err)
		assert.Empty(t, schema)
		assert.Equal(t, 0, res.Attributes().Len())
	})

	t.Run("err != nil and FailOnMissingMetadata=true returns error", func(t *testing.T) {
		det.failOnMissingMetadata = true
		_, _, err := det.Detect(t.Context())
		assert.ErrorContains(t, err, "eks metadata unavailable")
		assert.ErrorContains(t, err, isEKSErr.Error())
	})
}

func TestDetectNotEKSFailOnMissingMetadata(t *testing.T) {
	t.Setenv(kubernetesServiceHostEnvVar, "")
	cfg := CreateDefaultConfig()
	det := &detector{
		cfg:                   cfg,
		logger:                zap.NewNop(),
		apiProvider:           &mockAPIProvider{},
		imdsProvider:          &mockIMDSProvider{},
		ra:                    cfg.ResourceAttributes,
		rb:                    metadata.NewResourceBuilder(cfg.ResourceAttributes),
		utils:                 &mockDetectorUtils{},
		failOnMissingMetadata: true,
	}

	res, schemaURL, err := det.Detect(t.Context())
	require.EqualError(t, err, "eks metadata unavailable: not running on EKS")
	assert.Empty(t, schemaURL)
	assert.Equal(t, 0, res.Attributes().Len())
}

func TestNewDetectorOutsideCluster(t *testing.T) {
	isolateAWSConfig(t)
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	stubAPIProvider(t, func(aws.Config, string, k8sconfig.APIConfig) (apiprovider.Provider, error) {
		t.Fatal("the EKS API provider must not be created outside Kubernetes")
		return nil, nil
	})

	t.Run("default", func(t *testing.T) {
		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
		require.NoError(t, err)

		res, schemaURL, err := d.Detect(t.Context())
		require.NoError(t, err)
		assert.Empty(t, schemaURL)
		assert.Equal(t, 0, res.Attributes().Len())
	})

	t.Run("fail_on_missing_metadata", func(t *testing.T) {
		d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), true)
		require.NoError(t, err)

		res, _, err := d.Detect(t.Context())
		require.EqualError(t, err, "eks metadata unavailable: not running on EKS")
		assert.Equal(t, 0, res.Attributes().Len())
	})
}

func TestNewDetectorInvalidAPIConfig(t *testing.T) {
	cfg := CreateDefaultConfig()
	cfg.APIConfig.AuthType = "invalid"

	d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
	require.ErrorContains(t, err, "invalid authType for kubernetes")
	assert.Nil(t, d)
}

// TestDetectInitProviders checks that the providers are created by Detect from the
// configuration, that a failure is reported and retried, and that a success is kept.
func TestDetectInitProviders(t *testing.T) {
	t.Setenv(kubernetesServiceHostEnvVar, "1")
	t.Setenv("K8S_NODE_NAME", "i-123")

	cfg := CreateDefaultConfig()
	cfg.NodeFromEnvVar = "K8S_NODE_NAME"
	cfg.APIConfig = k8sconfigtypes.APIConfig{AuthType: k8sconfigtypes.AuthTypeKubeConfig, Context: "eks-context"}
	cfg.ResourceAttributes.CloudRegion.Enabled = true
	cfg.ResourceAttributes.HostID.Enabled = true
	cfg.ResourceAttributes.HostName.Enabled = true
	cfg.ResourceAttributes.K8sClusterName.Enabled = true

	initErr := errors.New("could not load cluster config")
	calls := 0
	stubAPIProvider(t, func(_ aws.Config, nodeName string, apiConf k8sconfig.APIConfig) (apiprovider.Provider, error) {
		calls++
		assert.Equal(t, "i-123", nodeName)
		assert.Equal(t, k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeKubeConfig, Context: "eks-context"}, apiConf)
		if calls == 1 {
			return nil, initErr
		}
		return &mockAPIProvider{
			clusterVersion: "v1.32.3-eks-d0fe756",
			nodeName:       nodeName,
			k8sMeta:        apiprovider.InstanceMetadata{InstanceID: "i-123", Region: "us-west-2"},
			apiMeta:        apiprovider.InstanceMetadata{ClusterName: "cluster", InstanceID: "i-123", Region: "us-west-2", Hostname: "i-123"},
		}, nil
	})

	det, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
	require.NoError(t, err)
	assert.Zero(t, calls, "NewDetector must not create the providers")
	det.(*detector).utils = &mockDetectorUtils{}

	// A failure to create the providers is reported even without fail_on_missing_metadata.
	_, _, err = det.Detect(t.Context())
	require.ErrorIs(t, err, initErr)
	assert.ErrorContains(t, err, "failed initializing eks detector")

	for range 2 {
		res, schemaURL, err := det.Detect(t.Context())
		require.NoError(t, err)
		assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
		assert.Equal(t, map[string]any{
			"cloud.provider":   "aws",
			"cloud.platform":   "aws_eks",
			"cloud.region":     "us-west-2",
			"host.id":          "i-123",
			"host.name":        "i-123",
			"k8s.cluster.name": "cluster",
		}, res.Attributes().AsRaw())
	}
	assert.Equal(t, 2, calls, "providers must be created once after a failed attempt")
	assert.NotNil(t, det.(*detector).imdsProvider)
}

func TestDetectAWSConfigError(t *testing.T) {
	t.Setenv(kubernetesServiceHostEnvVar, "1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	mountServiceAccountToken(t)
	stubAPIProvider(t, func(aws.Config, string, k8sconfig.APIConfig) (apiprovider.Provider, error) {
		t.Fatal("the EKS API provider must not be created without an AWS config")
		return nil, nil
	})

	det, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
	require.NoError(t, err)
	awsErr := errors.New("malformed shared config")
	det.(*detector).utils = &mockDetectorUtils{awsConfigErr: awsErr}

	_, _, err = det.Detect(t.Context())
	require.ErrorIs(t, err, awsErr)
}

// TestDetectPartialInClusterEnv checks that KUBERNETES_SERVICE_HOST without
// KUBERNETES_SERVICE_PORT is treated as not running in Kubernetes for in-cluster auth.
func TestDetectPartialInClusterEnv(t *testing.T) {
	for _, authType := range []k8sconfigtypes.AuthType{k8sconfigtypes.AuthTypeServiceAccount, k8sconfigtypes.AuthTypeNone} {
		t.Run(string(authType), func(t *testing.T) {
			t.Setenv(kubernetesServiceHostEnvVar, "10.96.0.1")
			t.Setenv("KUBERNETES_SERVICE_PORT", "")
			stubAPIProvider(t, func(aws.Config, string, k8sconfig.APIConfig) (apiprovider.Provider, error) {
				t.Fatal("the EKS API provider must not be created without KUBERNETES_SERVICE_PORT")
				return nil, nil
			})
			cfg := CreateDefaultConfig()
			cfg.APIConfig.AuthType = authType

			det, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
			require.NoError(t, err)
			det.(*detector).utils = &mockDetectorUtils{}
			res, schemaURL, err := det.Detect(t.Context())
			require.NoError(t, err)
			assert.Empty(t, schemaURL)
			assert.Equal(t, 0, res.Attributes().Len())

			det, err = NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, true)
			require.NoError(t, err)
			det.(*detector).utils = &mockDetectorUtils{}
			res, _, err = det.Detect(t.Context())
			require.ErrorIs(t, err, internal.ErrNotInKubernetes)
			assert.ErrorContains(t, err, "eks metadata unavailable")
			assert.Equal(t, 0, res.Attributes().Len())
		})
	}

	t.Run("kubeConfig", func(t *testing.T) {
		t.Setenv(kubernetesServiceHostEnvVar, "10.96.0.1")
		t.Setenv("KUBERNETES_SERVICE_PORT", "")
		t.Setenv(awsWebIdentityTokenFileEnvVar, "")
		t.Setenv(awsContainerAuthTokenFileEnvVar, "")
		calls := 0
		stubAPIProvider(t, func(aws.Config, string, k8sconfig.APIConfig) (apiprovider.Provider, error) {
			calls++
			return &mockAPIProvider{clusterVersion: "v1.25.0"}, nil
		})
		cfg := CreateDefaultConfig()
		cfg.APIConfig.AuthType = k8sconfigtypes.AuthTypeKubeConfig

		det, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
		require.NoError(t, err)
		det.(*detector).utils = &mockDetectorUtils{}
		_, _, err = det.Detect(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 1, calls, "kubeConfig auth does not need the in-cluster environment")
	})
}

// stubAPIProvider makes the detector create its EKS API provider with fn.
func stubAPIProvider(t *testing.T, fn func(aws.Config, string, k8sconfig.APIConfig) (apiprovider.Provider, error)) {
	t.Helper()
	orig := newAPIProvider
	newAPIProvider = fn
	t.Cleanup(func() { newAPIProvider = orig })
}

func TestNewDetectorWithAPIConfig(t *testing.T) {
	isolateAWSConfig(t)
	t.Setenv("KUBERNETES_SERVICE_HOST", "127.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "6443")
	cfg := CreateDefaultConfig()
	cfg.APIConfig.AuthType = k8sconfigtypes.AuthTypeNone

	d, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
	require.NoError(t, err)
	assert.NotNil(t, d)
}

func TestIsIMDSAccessible(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		expected bool
	}{
		{name: "accessible", status: http.StatusOK, expected: true},
		{name: "not accessible", status: http.StatusNotFound, expected: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateAWSConfig(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Connection", "close")
				if r.Method == http.MethodPut && r.URL.Path == "/latest/api/token" {
					w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "21600")
					_, _ = w.Write([]byte("token"))
					return
				}
				if r.URL.Path == "/latest/meta-data/instance-id" && tt.status == http.StatusOK {
					_, _ = w.Write([]byte("i-123"))
					return
				}
				w.WriteHeader(tt.status)
			}))
			t.Cleanup(srv.Close)
			t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", srv.URL)

			utils := eksDetectorUtils{cfg: CreateDefaultConfig(), logger: zap.NewNop()}
			assert.Equal(t, tt.expected, utils.isIMDSAccessible(t.Context()))
		})
	}
}

func TestCreateDefaultConfig(t *testing.T) {
	assert.Equal(t, Config{
		APIConfig:          k8sconfigtypes.APIConfig{AuthType: k8sconfigtypes.AuthTypeServiceAccount},
		ResourceAttributes: metadata.DefaultResourceAttributesConfig(),
	}, CreateDefaultConfig())
}

// isolateAWSConfig keeps the AWS SDK from reading the host's shared config and credentials.
func isolateAWSConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AWS_CONFIG_FILE", dir+"/config")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", dir+"/credentials")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_REGION", "us-east-1")
}

// mountServiceAccountToken mounts a service account token for the in-cluster check.
func mountServiceAccountToken(t *testing.T) {
	t.Helper()
	original := internal.ServiceAccountTokenPath
	internal.ServiceAccountTokenPath = filepath.Join(t.TempDir(), "token")
	t.Cleanup(func() { internal.ServiceAccountTokenPath = original })
	require.NoError(t, os.WriteFile(internal.ServiceAccountTokenPath, []byte("token"), 0o600))
}
