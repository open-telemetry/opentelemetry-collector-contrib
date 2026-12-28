// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package kubelet

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtls"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
)

func TestTLSRootCAsFromCAFile(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAFile:   certPath,
			CertFile: certPath,
			KeyFile:  keyFile,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromFile(t, certPath)))
}

func TestTLSRootCAsFromCAPem(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAPem:    configopaque.String(mustReadFile(t, certPath)),
			CertFile: certPath,
			KeyFile:  keyFile,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromPEM(t, mustReadFile(t, certPath))))
}

func TestServiceAccountRootCAsFromProviderCACertPath(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "localhost:9876",
		caCertPath: certPath,
		tokenPath:  "./testdata/token",
		cfg:        &ClientConfig{},
		logger:     zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromFile(t, certPath)))
}

func TestServiceAccountCAPemIgnoresMountedCA(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "localhost:9876",
		caCertPath: "/nonexistent/serviceaccount/ca.crt",
		tokenPath:  "./testdata/token",
		cfg: &ClientConfig{
			Config: configtls.Config{
				CAPem: configopaque.String(mustReadFile(t, certPath)),
			},
		},
		logger: zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromPEM(t, mustReadFile(t, certPath))))
}

func TestServiceAccountRootCAsFromCAFile(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "localhost:9876",
		caCertPath: "./testdata/mismatch.crt",
		tokenPath:  "./testdata/token",
		cfg: &ClientConfig{
			Config: configtls.Config{
				CAFile: certPath,
			},
		},
		logger: zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromFile(t, certPath)))
	require.False(t, got.RootCAs.Equal(expectedPoolFromFile(t, "./testdata/mismatch.crt")))
}

func TestTLSClientCertFromPEM(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAFile:  certPath,
			CertPem: configopaque.String(mustReadFile(t, certPath)),
			KeyPem:  configopaque.String(mustReadFile(t, keyFile)),
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)

	tcc := tlsClientConfigFromClient(t, client)
	require.NotNil(t, tcc.GetClientCertificate)
	cert, err := tcc.GetClientCertificate(nil)
	require.NoError(t, err)
	require.NotEmpty(t, cert.Certificate)

	want, err := tls.X509KeyPair(mustReadFile(t, certPath), mustReadFile(t, keyFile))
	require.NoError(t, err)
	require.Equal(t, want.Certificate, cert.Certificate)
}

func TestTLSConfigOptionsApplied(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAFile:           certPath,
			CertFile:         certPath,
			KeyFile:          keyFile,
			MinVersion:       "1.3",
			MaxVersion:       "1.3",
			CipherSuites:     []string{"TLS_AES_128_GCM_SHA256"},
			CurvePreferences: []string{"P256"},
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)

	tcc := tlsClientConfigFromClient(t, client)
	require.Equal(t, uint16(tls.VersionTLS13), tcc.MinVersion)
	require.Equal(t, uint16(tls.VersionTLS13), tcc.MaxVersion)
	require.Equal(t, []uint16{tls.TLS_AES_128_GCM_SHA256}, tcc.CipherSuites)
	require.Equal(t, []tls.CurveID{tls.CurveP256}, tcc.CurvePreferences)
}

func TestTLSIncludeSystemCACertsPool(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAFile:                   certPath,
			CertFile:                 certPath,
			KeyFile:                  keyFile,
			IncludeSystemCACertsPool: true,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromFile(t, certPath)))
}

func TestTLSDefaultCurvePreferencesNil(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAFile:   certPath,
			CertFile: certPath,
			KeyFile:  keyFile,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)

	tcc := tlsClientConfigFromClient(t, client)
	require.Nil(t, tcc.CurvePreferences)
	require.Equal(t, uint16(0), tcc.MinVersion)
}

func TestDialerTimeout(t *testing.T) {
	const timeout = 100 * time.Millisecond
	unroutable := "192.0.2.1:10250"

	tests := []struct {
		name     string
		provider func(t *testing.T) (ClientProvider, error)
	}{
		{
			name: "tls",
			provider: func(_ *testing.T) (ClientProvider, error) {
				return NewClientProvider(unroutable, &ClientConfig{
					APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
					Config: configtls.Config{
						CAFile:   certPath,
						CertFile: certPath,
						KeyFile:  keyFile,
					},
				}, zap.NewNop(), WithDialerTimeout(timeout))
			},
		},
		{
			name: "serviceAccount",
			provider: func(_ *testing.T) (ClientProvider, error) {
				var o clientProviderOptions
				WithDialerTimeout(timeout)(&o)
				return &saClientProvider{
					endpoint:   unroutable,
					caCertPath: certPath,
					tokenPath:  "./testdata/token",
					cfg:        &ClientConfig{},
					logger:     zap.NewNop(),
					opts:       o,
				}, nil
			},
		},
		{
			name: "none",
			provider: func(_ *testing.T) (ClientProvider, error) {
				return NewClientProvider(unroutable, &ClientConfig{
					APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone},
				}, zap.NewNop(), WithDialerTimeout(timeout))
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := tt.provider(t)
			require.NoError(t, err)
			client, err := p.BuildClient()
			require.NoError(t, err)

			start := time.Now()
			_, err = client.Get("/")
			elapsed := time.Since(start)
			require.ErrorContains(t, err, "i/o timeout")
			require.GreaterOrEqual(t, elapsed, timeout)
			require.Less(t, elapsed, 3*time.Second, "dial should fail quickly with a short timeout, took %s: %v", elapsed, err)
		})
	}
}

func TestTLSInsecureCipherSuitesApplied(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAFile:                      certPath,
			CertFile:                    certPath,
			KeyFile:                     keyFile,
			CipherSuites:                []string{"TLS_RSA_WITH_AES_128_CBC_SHA"},
			IncludeInsecureCipherSuites: true,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)

	tcc := tlsClientConfigFromClient(t, client)
	require.Equal(t, []uint16{tls.TLS_RSA_WITH_AES_128_CBC_SHA}, tcc.CipherSuites)
}

func TestServiceAccountMissingCAErrors(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "localhost:9876",
		caCertPath: "./testdata/does-not-exist.crt",
		tokenPath:  "./testdata/token",
		cfg:        &ClientConfig{},
		logger:     zap.NewNop(),
	}
	_, err := p.BuildClient()
	require.Error(t, err)
}

func TestTLSCAPemOnlyIsAccepted(t *testing.T) {
	_, err := loadKubeletTLSConfig(&ClientConfig{
		Config: configtls.Config{
			CAPem:    configopaque.String(mustReadFile(t, certPath)),
			CertFile: certPath,
			KeyFile:  keyFile,
		},
	}, "", true)
	require.NoError(t, err)
}

func TestK8sAttributesProcessorDefaultClientConfig(t *testing.T) {
	// k8sattributesprocessor builds ClientConfig from APIConfig + InsecureSkipVerify only.
	cfg := &ClientConfig{
		APIConfig:          k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
		InsecureSkipVerify: false,
	}
	p := &saClientProvider{
		endpoint:   "localhost:9876",
		caCertPath: certPath,
		tokenPath:  "./testdata/token",
		cfg:        cfg,
		logger:     zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromFile(t, certPath)))
}

func TestAWSContainerInsightReceiverDefaultClientConfig(t *testing.T) {
	// awscontainerinsightreceiver builds ClientConfig with serviceAccount auth only.
	cfg := &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeServiceAccount},
	}
	p := &saClientProvider{
		endpoint:   "localhost:9876",
		caCertPath: certPath,
		tokenPath:  "./testdata/token",
		cfg:        cfg,
		logger:     zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)

	got := tlsClientConfigFromClient(t, client)
	require.True(t, got.RootCAs.Equal(expectedPoolFromFile(t, certPath)))
}

func TestLoadKubeletTLSConfigDoesNotMutateCaller(t *testing.T) {
	cfg := &ClientConfig{
		APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
		Config: configtls.Config{
			CAFile:                   certPath,
			CertFile:                 certPath,
			KeyFile:                  keyFile,
			IncludeSystemCACertsPool: false,
		},
	}
	p, err := NewClientProvider("localhost:9876", cfg, zap.NewNop())
	require.NoError(t, err)
	_, err = p.BuildClient()
	require.NoError(t, err)
	require.False(t, cfg.IncludeSystemCACertsPool)
	require.Equal(t, certPath, cfg.CAFile)
}

func tlsClientConfigFromClient(t *testing.T, c Client) *tls.Config {
	t.Helper()
	tr := httpTransportFromClient(t, c)
	require.NotNil(t, tr.TLSClientConfig)
	return tr.TLSClientConfig
}

func httpTransportFromClient(t *testing.T, c Client) *http.Transport {
	t.Helper()
	rt := c.(*clientImpl).httpClient.Transport
	for {
		if tr, ok := rt.(*http.Transport); ok {
			return tr
		}
		wrapper, ok := rt.(interface{ WrappedRoundTripper() http.RoundTripper })
		require.True(t, ok, "unexpected transport type %T", rt)
		rt = wrapper.WrappedRoundTripper()
	}
}

func expectedPoolFromFile(t *testing.T, path string) *x509.CertPool {
	t.Helper()
	return expectedPoolFromPEM(t, mustReadFile(t, path))
}

func expectedPoolFromPEM(t *testing.T, pem []byte) *x509.CertPool {
	t.Helper()
	pool, err := x509.SystemCertPool()
	require.NoError(t, err)
	require.True(t, pool.AppendCertsFromPEM(pem))
	return pool
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}
