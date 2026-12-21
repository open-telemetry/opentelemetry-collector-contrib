// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sconfig

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig/k8sconfigtypes"
)

// Keep the dependency-light copy aligned with the original configuration while
// preserving the original defined types for existing consumers.
func TestAPIConfigTypesMatch(t *testing.T) {
	original := reflect.TypeFor[APIConfig]()
	lightweight := reflect.TypeFor[k8sconfigtypes.APIConfig]()
	assert.Equal(t, original.NumField(), lightweight.NumField(),
		"keep APIConfig fields in k8sconfig and k8sconfigtypes aligned; update FromConfigTypes and its tests when adding a field")

	for originalField := range original.Fields() {
		t.Run(originalField.Name, func(t *testing.T) {
			lightweightField, ok := lightweight.FieldByName(originalField.Name)
			require.True(t, ok, "add the matching field to k8sconfigtypes.APIConfig and update FromConfigTypes and its tests")

			expectedType := originalField.Type
			if expectedType == reflect.TypeFor[AuthType]() {
				expectedType = reflect.TypeFor[k8sconfigtypes.AuthType]()
			}
			assert.Equal(t, expectedType, lightweightField.Type,
				"keep APIConfig field types aligned and update FromConfigTypes and its tests")
			assert.Equal(t, originalField.Tag, lightweightField.Tag,
				"keep APIConfig struct tags aligned so both types use the same configuration keys")
		})
	}
}

func TestAuthTypesMatch(t *testing.T) {
	tests := []struct {
		name        string
		original    AuthType
		lightweight k8sconfigtypes.AuthType
	}{
		{"none", AuthTypeNone, k8sconfigtypes.AuthTypeNone},
		{"serviceAccount", AuthTypeServiceAccount, k8sconfigtypes.AuthTypeServiceAccount},
		{"kubeConfig", AuthTypeKubeConfig, k8sconfigtypes.AuthTypeKubeConfig},
		{"tls", AuthTypeTLS, k8sconfigtypes.AuthTypeTLS},
	}
	assert.Len(t, authTypes, len(tests),
		"update both authentication definitions and this compatibility table when supported auth types change")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, string(tt.original), string(tt.lightweight),
				"keep matching authentication constants in k8sconfig and k8sconfigtypes aligned")
			assert.True(t, authTypes[tt.original], "keep the compatibility table aligned with supported authentication types")
			assert.NoError(t, (k8sconfigtypes.APIConfig{AuthType: tt.lightweight}).Validate())
		})
	}
}

func TestFromConfigTypes(t *testing.T) {
	for _, authType := range []k8sconfigtypes.AuthType{
		k8sconfigtypes.AuthTypeNone,
		k8sconfigtypes.AuthTypeServiceAccount,
		k8sconfigtypes.AuthTypeKubeConfig,
		k8sconfigtypes.AuthTypeTLS,
	} {
		t.Run(string(authType), func(t *testing.T) {
			cfg := k8sconfigtypes.APIConfig{
				AuthType:     authType,
				Context:      "custom-context",
				KubeAPIQPS:   25.5,
				KubeAPIBurst: 50,
			}
			converted := FromConfigTypes(cfg)
			assert.Equal(t, APIConfig{
				AuthType:     AuthType(authType),
				Context:      "custom-context",
				KubeAPIQPS:   25.5,
				KubeAPIBurst: 50,
			}, converted)
			assert.NoError(t, converted.Validate())
		})
	}
}

func TestCustomKubeconfigPath(t *testing.T) {
	const (
		defaultServer = "https://default-kubeconfig.example:6443"
		customServer  = "https://custom-kubeconfig.example:6443"
	)

	// Write two kubeconfigs pointing at distinct servers, one acting as the
	// default and one as the custom path. Both live in temp dirs so existing
	// kubeconfig setups are left untouched.
	defaultPath := filepath.Join(t.TempDir(), "config")
	writeKubeconfig(t, defaultPath, defaultServer)
	customPath := filepath.Join(t.TempDir(), "config")
	writeKubeconfig(t, customPath, customServer)

	tests := []struct {
		name           string
		kubeConfigPath string
		wantServer     string
	}{
		{
			name:           "default kubeconfig",
			kubeConfigPath: "",
			wantServer:     defaultServer,
		},
		{
			name:           "custom kubeconfig",
			kubeConfigPath: customPath,
			wantServer:     customServer,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KUBECONFIG", defaultPath)

			restConfig, err := CreateRestConfig(APIConfig{
				AuthType:       AuthTypeKubeConfig,
				KubeConfigPath: tt.kubeConfigPath,
			})
			require.NoError(t, err)
			assert.Equal(t, tt.wantServer, restConfig.Host,
				"CreateRestConfig must load the server from the expected kubeconfig")
		})
	}
}

func writeKubeconfig(t *testing.T, path, server string) {
	t.Helper()
	contents := `apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: ` + server + `
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user:
    token: fake-token
`
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
}

func TestFromConfigTypesPreservesValidation(t *testing.T) {
	for _, cfg := range []k8sconfigtypes.APIConfig{
		{},
		{AuthType: "invalid"},
		{AuthType: k8sconfigtypes.AuthTypeServiceAccount},
		{AuthType: k8sconfigtypes.AuthTypeServiceAccount, KubeAPIQPS: -1},
		{AuthType: k8sconfigtypes.AuthTypeServiceAccount, KubeAPIBurst: -1},
	} {
		assert.Equal(t, cfg.Validate(), FromConfigTypes(cfg).Validate())
	}
}
