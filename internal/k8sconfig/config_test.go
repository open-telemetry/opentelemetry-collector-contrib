// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sconfig

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/client-go/rest"
)

func TestAPIConfigValidate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		desc        string
		cfg         APIConfig
		expectedErr string
	}{
		{
			desc: "valid service account auth",
			cfg:  APIConfig{AuthType: AuthTypeServiceAccount},
		},
		{
			desc: "valid none auth",
			cfg:  APIConfig{AuthType: AuthTypeNone},
		},
		{
			desc:        "invalid auth type",
			cfg:         APIConfig{AuthType: "invalid"},
			expectedErr: "invalid authType for kubernetes: invalid",
		},
		{
			desc: "zero qps and burst are valid (uses client-go defaults)",
			cfg:  APIConfig{AuthType: AuthTypeServiceAccount, KubeAPIQPS: 0, KubeAPIBurst: 0},
		},
		{
			desc: "positive qps and burst are valid",
			cfg:  APIConfig{AuthType: AuthTypeServiceAccount, KubeAPIQPS: 100, KubeAPIBurst: 200},
		},
		{
			desc:        "negative qps is invalid",
			cfg:         APIConfig{AuthType: AuthTypeServiceAccount, KubeAPIQPS: -1},
			expectedErr: "kube_api_qps must be greater than 0",
		},
		{
			desc:        "negative burst is invalid",
			cfg:         APIConfig{AuthType: AuthTypeServiceAccount, KubeAPIBurst: -1},
			expectedErr: "kube_api_burst must be greater than 0",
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

func TestCreateRestConfigAppliesRateLimits(t *testing.T) {
	// AuthTypeNone requires only KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT.
	t.Setenv("KUBERNETES_SERVICE_HOST", "127.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "6443")

	tests := []struct {
		desc          string
		cfg           APIConfig
		expectedQPS   float32
		expectedBurst int
	}{
		{
			desc:          "zero values do not override rest.Config (client-go applies its own defaults at request time)",
			cfg:           APIConfig{AuthType: AuthTypeNone, KubeAPIQPS: 0, KubeAPIBurst: 0},
			expectedQPS:   0,
			expectedBurst: 0,
		},
		{
			desc:          "custom qps and burst are written to rest.Config",
			cfg:           APIConfig{AuthType: AuthTypeNone, KubeAPIQPS: 100, KubeAPIBurst: 200},
			expectedQPS:   100,
			expectedBurst: 200,
		},
		{
			desc:          "only qps set, burst unchanged",
			cfg:           APIConfig{AuthType: AuthTypeNone, KubeAPIQPS: 50},
			expectedQPS:   50,
			expectedBurst: 0,
		},
		{
			desc:          "only burst set, qps unchanged",
			cfg:           APIConfig{AuthType: AuthTypeNone, KubeAPIBurst: 50},
			expectedQPS:   0,
			expectedBurst: 50,
		},
	}

	for _, tt := range tests {
		t.Run(tt.desc, func(t *testing.T) {
			rc, err := CreateRestConfig(tt.cfg)
			require.NoError(t, err)
			assert.Equal(t, tt.expectedQPS, rc.QPS)
			assert.Equal(t, tt.expectedBurst, rc.Burst)
		})
	}
}

func TestCreateRestConfigUnsupportedAuthType(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")

	rc, err := CreateRestConfig(APIConfig{AuthType: AuthTypeTLS})
	require.ErrorContains(t, err, "unsupported auth_type")
	assert.Nil(t, rc)
}

func TestCreateRestConfigDisablesSystemProxy(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	t.Setenv("HTTPS_PROXY", "http://192.0.2.1:1234")
	t.Setenv("NO_PROXY", "")

	rc, err := CreateRestConfig(APIConfig{AuthType: AuthTypeNone})
	require.NoError(t, err)

	roundTripper, err := rest.TransportFor(rc)
	require.NoError(t, err)

	for {
		wrapper, ok := roundTripper.(utilnet.RoundTripperWrapper)
		if !ok {
			break
		}
		roundTripper = wrapper.WrappedRoundTripper()
	}

	transport, ok := roundTripper.(*http.Transport)
	require.Truef(t, ok, "unexpected transport type %T", roundTripper)
	require.NotNil(t, transport.Proxy)

	req, err := http.NewRequest(http.MethodGet, "https://kubernetes.default.svc", http.NoBody)
	require.NoError(t, err)
	proxyURL, err := transport.Proxy(req)
	require.NoError(t, err)
	assert.Nil(t, proxyURL)
}

func TestCustomKubeconfigPath(t *testing.T) {
	const (
		defaultServer = "https://default-kubeconfig.example:6443"
		customServer  = "https://custom-kubeconfig.example:6443"
		otherServer   = "https://other-kubeconfig.example:6443"
	)

	// Write two kubeconfigs pointing at distinct servers, one acting as the
	// default and one as the custom path. Both live in temp dirs so existing
	// kubeconfig setups are left untouched.
	defaultPath := filepath.Join(t.TempDir(), "config")
	writeKubeconfig(t, defaultPath, defaultServer)
	customPath := filepath.Join(t.TempDir(), "config")
	writeKubeconfig(t, customPath, customServer)

	// A kubeconfig with a non-default context lets us verify that
	// kubeconfig_file and context work together.
	multiContextPath := filepath.Join(t.TempDir(), "config")
	writeMultiContextKubeconfig(t, multiContextPath, customServer, otherServer)

	tests := []struct {
		name           string
		kubeConfigFile string
		context        string
		wantServer     string
		wantErr        string
	}{
		{
			name:           "default kubeconfig",
			kubeConfigFile: "",
			wantServer:     defaultServer,
		},
		{
			name:           "custom kubeconfig",
			kubeConfigFile: customPath,
			wantServer:     customServer,
		},
		{
			name:           "custom kubeconfig with context override",
			kubeConfigFile: multiContextPath,
			context:        "other",
			wantServer:     otherServer,
		},
		{
			name:           "non-existent kubeconfig path errors",
			kubeConfigFile: filepath.Join(t.TempDir(), "does-not-exist"),
			wantErr:        "error connecting to k8s with auth_type=kubeConfig",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KUBECONFIG", defaultPath)

			restConfig, err := CreateRestConfig(APIConfig{
				AuthType:       AuthTypeKubeConfig,
				KubeConfigFile: tt.kubeConfigFile,
				Context:        tt.context,
			})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, restConfig)
				return
			}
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

// writeMultiContextKubeconfig writes a kubeconfig with a current "test" context
// and a non-default "other" context, each pointing at a distinct server.
func writeMultiContextKubeconfig(t *testing.T, path, testServer, otherServer string) {
	t.Helper()
	contents := `apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: ` + testServer + `
- name: other
  cluster:
    server: ` + otherServer + `
contexts:
- name: test
  context:
    cluster: test
    user: test
- name: other
  context:
    cluster: other
    user: test
current-context: test
users:
- name: test
  user:
    token: fake-token
`
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
}
