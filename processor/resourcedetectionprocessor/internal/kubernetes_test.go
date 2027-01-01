// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package internal

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig/k8sconfigtypes"
)

func TestCheckInCluster(t *testing.T) {
	tests := []struct {
		name     string
		authType k8sconfigtypes.AuthType
		host     string
		port     string
		noToken  bool
		wantErr  error
	}{
		{name: "service account in a pod", authType: k8sconfigtypes.AuthTypeServiceAccount, host: "10.96.0.1", port: "443"},
		{name: "service account in a pod without a token", authType: k8sconfigtypes.AuthTypeServiceAccount, host: "10.96.0.1", port: "443", noToken: true, wantErr: ErrNotInKubernetes},
		{name: "service account outside a pod", authType: k8sconfigtypes.AuthTypeServiceAccount, wantErr: ErrNotInKubernetes},
		{name: "service account without port", authType: k8sconfigtypes.AuthTypeServiceAccount, host: "10.96.0.1", wantErr: ErrNotInKubernetes},
		{name: "none in a pod without a token", authType: k8sconfigtypes.AuthTypeNone, host: "10.96.0.1", port: "443", noToken: true},
		{name: "none outside a pod", authType: k8sconfigtypes.AuthTypeNone, wantErr: ErrNotInKubernetes},
		{name: "tls outside a pod", authType: k8sconfigtypes.AuthTypeTLS, wantErr: ErrNotInKubernetes},
		{name: "kubeconfig outside a pod without a token", authType: k8sconfigtypes.AuthTypeKubeConfig, noToken: true},
	}
	original := ServiceAccountTokenPath
	t.Cleanup(func() { ServiceAccountTokenPath = original })
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KUBERNETES_SERVICE_HOST", tt.host)
			t.Setenv("KUBERNETES_SERVICE_PORT", tt.port)
			ServiceAccountTokenPath = filepath.Join(t.TempDir(), "token")
			if !tt.noToken {
				require.NoError(t, os.WriteFile(ServiceAccountTokenPath, []byte("token"), 0o600))
			}
			err := CheckInCluster(k8sconfigtypes.APIConfig{AuthType: tt.authType})
			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}
