// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

// TODO review if tests should succeed on Windows

package kubelet

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configtls"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.uber.org/zap"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
)

const (
	certPath             = "./testdata/testcert.crt"
	keyFile              = "./testdata/testkey.key"
	errSignedByUnknownCA = "tls: failed to verify certificate: x509: certificate signed by unknown authority"
)

func TestClient(t *testing.T) {
	tr := &fakeRoundTripper{}
	baseURL := "http://localhost:9876"
	client := &clientImpl{
		baseURL:    baseURL,
		httpClient: http.Client{Transport: tr},
	}
	require.False(t, tr.closed)
	resp, err := client.Get("/foo")
	require.NoError(t, err)
	require.Equal(t, "hello", string(resp))
	require.True(t, tr.closed)
	require.Equal(t, baseURL+"/foo", tr.url)
	require.Len(t, tr.header, 1)
	require.Equal(t, "application/json", tr.header["Content-Type"][0])
	require.Equal(t, http.MethodGet, tr.method)
}

func TestNewTLSClientProvider(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{
			AuthType: k8sconfig.AuthTypeTLS,
		},
		Config: configtls.Config{
			CAFile:   certPath,
			CertFile: certPath,
			KeyFile:  keyFile,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	client, err := p.BuildClient()
	require.NoError(t, err)
	c := client.(*clientImpl)
	tcc := c.httpClient.Transport.(*http.Transport).TLSClientConfig
	require.Len(t, tcc.Certificates, 1)
	require.NotNil(t, tcc.RootCAs)
}

func TestNewSAClientProvider(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{
			AuthType: k8sconfig.AuthTypeServiceAccount,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	require.NotNil(t, p)
	_, ok := p.(*saClientProvider)
	require.True(t, ok)
}

func TestNewKubeConfigClientProvider(t *testing.T) {
	p, err := NewClientProvider("localhost:9876", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{
			AuthType: k8sconfig.AuthTypeKubeConfig,
		},
	}, zap.NewNop())
	require.NoError(t, err)
	require.NotNil(t, p)
	_, ok := p.(*kubeConfigClientProvider)
	require.True(t, ok)
}

func TestDefaultTLSClient(t *testing.T) {
	endpoint := "localhost:9876"
	client, err := defaultTLSClient(endpoint, true, &x509.CertPool{}, nil, nil, zap.NewNop())
	require.NoError(t, err)
	require.NotNil(t, client.httpClient.Transport)
	require.Equal(t, "https://"+endpoint, client.baseURL)
}

func TestSvcAcctClient(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		// Check if call is authenticated using token from test file
		assert.Equal(t, "Bearer s3cr3t", req.Header.Get("Authorization"))
		_, err := rw.Write([]byte(`OK`))
		assert.NoError(t, err)
	}))
	cert, err := tls.LoadX509KeyPair(certPath, keyFile)
	require.NoError(t, err)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	p := &saClientProvider{
		endpoint:   server.Listener.Addr().String(),
		caCertPath: certPath,
		tokenPath:  "./testdata/token",
		cfg: &ClientConfig{
			InsecureSkipVerify: false,
		},
		logger: zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)
	resp, err := client.Get("/")
	require.NoError(t, err)
	require.Equal(t, []byte(`OK`), resp)
}

func TestSAClientCustomCA(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		// Check if call is authenticated using token from test file
		assert.Equal(t, "Bearer s3cr3t", req.Header.Get("Authorization"))
		_, err := rw.Write([]byte(`OK`))
		assert.NoError(t, err)
	}))
	cert, err := tls.LoadX509KeyPair(certPath, keyFile)
	require.NoError(t, err)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	p := &saClientProvider{
		endpoint:   server.Listener.Addr().String(),
		caCertPath: certPath,
		tokenPath:  "./testdata/token",
		cfg: &ClientConfig{
			InsecureSkipVerify: false,
			Config: configtls.Config{
				CAFile: certPath,
			},
		},
		logger: zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)
	resp, err := client.Get("/")
	require.NoError(t, err)
	require.Equal(t, []byte(`OK`), resp)
}

func TestSAClientBadTLS(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`OK`))
	}))
	cert, err := tls.LoadX509KeyPair(certPath, keyFile)
	require.NoError(t, err)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	defer server.Close()

	p := &saClientProvider{
		endpoint:   server.Listener.Addr().String(),
		caCertPath: "./testdata/mismatch.crt",
		tokenPath:  "./testdata/token",
		cfg: &ClientConfig{
			InsecureSkipVerify: false,
		},
		logger: zap.NewNop(),
	}
	client, err := p.BuildClient()
	require.NoError(t, err)
	_, err = client.Get("/")
	require.ErrorContains(t, err, errSignedByUnknownCA)
}

func TestNewKubeConfigClient(t *testing.T) {
	tests := []struct {
		name    string
		cluster string
		context string
	}{
		{
			name:    "current context",
			cluster: "my-cluster-1",
			context: "",
		},
		{
			name:    "override context",
			cluster: "my-cluster-2",
			context: "my-context-2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				// Check if call is authenticated using provided kubeconfig
				assert.Equal(t, "Bearer my-token", req.Header.Get("Authorization"))
				assert.Equal(t, "/api/v1/nodes/nodename/proxy/", req.URL.EscapedPath())
				// Send response to be tested
				_, err := rw.Write([]byte(`OK`))
				assert.NoError(t, err)
			}))
			server.StartTLS()
			defer server.Close()

			kubeConfig, err := clientcmd.LoadFromFile("testdata/kubeconfig")
			require.NoError(t, err)
			kubeConfig.Clusters[tt.cluster].Server = "https://" + server.Listener.Addr().String()
			tempKubeConfig := filepath.Join(t.TempDir(), "kubeconfig")
			require.NoError(t, clientcmd.WriteToFile(*kubeConfig, tempKubeConfig))
			t.Setenv("KUBECONFIG", tempKubeConfig)

			p, err := NewClientProvider("nodename", &ClientConfig{
				APIConfig: k8sconfig.APIConfig{
					AuthType: k8sconfig.AuthTypeKubeConfig,
					Context:  tt.context,
				},
				InsecureSkipVerify: true,
			}, zap.NewNop())
			require.NoError(t, err)
			require.NotNil(t, p)
			client, err := p.BuildClient()
			require.NoError(t, err)
			resp, err := client.Get("/")
			require.NoError(t, err)
			require.Equal(t, []byte(`OK`), resp)
		})
	}
}

// testClientProviders builds a provider of each auth type that sends requests
// to addr, a TLS server for every type but "none".
var testClientProviders = []struct {
	name     string
	useTLS   bool
	provider func(t *testing.T, addr string, opts ...ClientProviderOption) ClientProvider
}{
	{
		name:   "kubeConfig",
		useTLS: true,
		provider: func(t *testing.T, addr string, opts ...ClientProviderOption) ClientProvider {
			kubeConfig, err := clientcmd.LoadFromFile("testdata/kubeconfig")
			require.NoError(t, err)
			kubeConfig.Clusters["my-cluster-1"].Server = "https://" + addr
			tempKubeConfig := filepath.Join(t.TempDir(), "kubeconfig")
			require.NoError(t, clientcmd.WriteToFile(*kubeConfig, tempKubeConfig))
			t.Setenv("KUBECONFIG", tempKubeConfig)
			p, err := NewClientProvider("nodename", &ClientConfig{
				APIConfig:          k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeKubeConfig},
				InsecureSkipVerify: true,
			}, zap.NewNop(), opts...)
			require.NoError(t, err)
			return p
		},
	},
	{
		name:   "serviceAccount",
		useTLS: true,
		provider: func(_ *testing.T, addr string, opts ...ClientProviderOption) ClientProvider {
			// Built directly to point at test token and CA files instead of
			// the in-cluster service account paths.
			var o clientProviderOptions
			for _, opt := range opts {
				opt(&o)
			}
			return &saClientProvider{
				endpoint:   addr,
				caCertPath: certPath,
				tokenPath:  "./testdata/token",
				cfg:        &ClientConfig{},
				logger:     zap.NewNop(),
				opts:       o,
			}
		},
	},
	{
		name:   "tls",
		useTLS: true,
		provider: func(t *testing.T, addr string, opts ...ClientProviderOption) ClientProvider {
			p, err := NewClientProvider(addr, &ClientConfig{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeTLS},
				Config: configtls.Config{
					CAFile:   certPath,
					CertFile: certPath,
					KeyFile:  keyFile,
				},
			}, zap.NewNop(), opts...)
			require.NoError(t, err)
			return p
		},
	},
	{
		name: "none",
		provider: func(t *testing.T, addr string, opts ...ClientProviderOption) ClientProvider {
			p, err := NewClientProvider("http://"+addr, &ClientConfig{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone},
			}, zap.NewNop(), opts...)
			require.NoError(t, err)
			return p
		},
	},
}

func TestClientsDoNotFollowRedirects(t *testing.T) {
	cert, err := tls.LoadX509KeyPair(certPath, keyFile)
	require.NoError(t, err)

	for _, tt := range testClientProviders {
		for _, withTelemetry := range []bool{false, true} {
			name := tt.name
			if withTelemetry {
				name += "/with telemetry"
			}
			t.Run(name, func(t *testing.T) {
				var targetRequests atomic.Int32
				var targetAuthorization atomic.Value
				target := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
					targetRequests.Add(1)
					targetAuthorization.Store(req.Header.Get("Authorization"))
					_, _ = rw.Write([]byte(`{}`))
				}))
				defer target.Close()
				location := target.URL + "/stats/summary"

				var kubeletRequests atomic.Int32
				kubelet := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
					kubeletRequests.Add(1)
					http.Redirect(rw, req, location, http.StatusTemporaryRedirect)
				}))
				if tt.useTLS {
					kubelet.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
					kubelet.StartTLS()
				} else {
					kubelet.Start()
				}
				defer kubelet.Close()

				var opts []ClientProviderOption
				if withTelemetry {
					set := componenttest.NewNopTelemetrySettings()
					set.MeterProvider = sdkmetric.NewMeterProvider()
					set.TracerProvider = sdktrace.NewTracerProvider()
					opts = append(opts, WithTelemetrySettings(set))
				}

				client, err := tt.provider(t, kubelet.Listener.Addr().String(), opts...).BuildClient()
				require.NoError(t, err)
				resp, err := client.Get("/stats/summary")
				assert.Equal(t, int32(1), kubeletRequests.Load())
				assert.Zero(t, targetRequests.Load(), "redirect target must not be called")
				assert.Nil(t, targetAuthorization.Load(), "redirect target must not receive an Authorization header")
				require.ErrorContains(t, err, `"307 Temporary Redirect"`)
				require.ErrorContains(t, err, "redirects are not followed")
				require.ErrorContains(t, err, location)
				require.Nil(t, resp)
			})
		}
	}
}

func TestBuildEndpoint(t *testing.T) {
	tests := []struct {
		name          string
		endpoint      string
		useSecurePort bool
		wantRegex     string
	}{
		{
			name:          "default secure",
			endpoint:      "",
			useSecurePort: true,
			wantRegex:     `^https://.+:10250$`,
		},
		{
			name:          "default read only",
			endpoint:      "",
			useSecurePort: false,
			wantRegex:     `^http://.+:10255$`,
		},
		{
			name:          "prepended https",
			endpoint:      "hostname:12345",
			useSecurePort: true,
			wantRegex:     `^https://hostname:12345$`,
		},
		{
			name:          "prepended http",
			endpoint:      "hostname:12345",
			useSecurePort: false,
			wantRegex:     `^http://hostname:12345$`,
		},
		{
			name:          "unchanged",
			endpoint:      "https://host.name:12345",
			useSecurePort: true,
			wantRegex:     `^https://host\.name:12345$`,
		},
	}
	for _, tt := range tests {
		got, err := buildEndpoint(tt.endpoint, tt.useSecurePort, zap.NewNop())
		require.NoError(t, err)
		matched, err := regexp.MatchString(tt.wantRegex, got)
		require.NoError(t, err)
		assert.True(t, matched, "endpoint %s doesn't match regexp %v", got, tt.wantRegex)
	}
}

func TestBadAuthType(t *testing.T) {
	_, err := NewClientProvider("foo", &ClientConfig{
		APIConfig: k8sconfig.APIConfig{
			AuthType: "bar",
		},
	}, zap.NewNop())
	require.Error(t, err)
}

func TestTLSMissingCAFile(t *testing.T) {
	p := &tlsClientProvider{
		endpoint: "",
		cfg:      &ClientConfig{},
		logger:   zap.NewNop(),
	}
	_, err := p.BuildClient()
	require.Error(t, err)
}

func TestTLSMissingCertFile(t *testing.T) {
	p := tlsClientProvider{
		endpoint: "",
		cfg: &ClientConfig{
			Config: configtls.Config{
				CAFile: certPath,
			},
		},
		logger: zap.NewNop(),
	}
	_, err := p.BuildClient()
	require.Error(t, err)
}

func TestSABadCertPath(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "foo",
		caCertPath: "bar",
		cfg:        &ClientConfig{},
		tokenPath:  "baz",
		logger:     zap.NewNop(),
	}
	_, err := p.BuildClient()
	require.Error(t, err)
}

func TestSABadTokenPath(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "foo",
		caCertPath: certPath,
		cfg:        &ClientConfig{},
		tokenPath:  "bar",
		logger:     zap.NewNop(),
	}
	_, err := p.BuildClient()
	require.Error(t, err)
}

func TestTLSDefaultEndpoint(t *testing.T) {
	client, err := defaultTLSClient("", true, nil, nil, nil, zap.NewNop())
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(client.baseURL, "https://"))
	require.True(t, strings.HasSuffix(client.baseURL, ":10250"))
}

func TestBuildReq(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "localhost:9876",
		caCertPath: certPath,
		cfg:        &ClientConfig{},
		tokenPath:  "./testdata/token",
		logger:     zap.NewNop(),
	}
	cl, err := p.BuildClient()
	require.NoError(t, err)
	req, err := cl.(*clientImpl).buildReq(t.Context(), "/foo")
	require.NoError(t, err)
	require.NotNil(t, req)
}

func TestBuildBadReq(t *testing.T) {
	p := &saClientProvider{
		endpoint:   "[]localhost:9876",
		caCertPath: certPath,
		cfg:        &ClientConfig{},
		tokenPath:  "./testdata/token",
		logger:     zap.NewNop(),
	}
	cl, err := p.BuildClient()
	require.NoError(t, err)
	require.NoError(t, err)
	_, err = cl.(*clientImpl).buildReq(t.Context(), "")
	require.Error(t, err)
}

func TestFailedRT(t *testing.T) {
	tr := &fakeRoundTripper{failOnRT: true}
	baseURL := "http://localhost:9876"
	client := &clientImpl{
		baseURL:    baseURL,
		httpClient: http.Client{Transport: tr},
	}
	_, err := client.Get("/foo")
	require.Error(t, err)
}

func TestBadReq(t *testing.T) {
	tr := &fakeRoundTripper{}
	baseURL := "http://[]localhost:9876"
	client := &clientImpl{
		baseURL:    baseURL,
		httpClient: http.Client{Transport: tr},
	}
	_, err := client.Get("")
	require.Error(t, err)
}

func TestErrOnClose(t *testing.T) {
	tr := &fakeRoundTripper{errOnClose: true}
	baseURL := "http://localhost:9876"
	client := &clientImpl{
		baseURL:    baseURL,
		httpClient: http.Client{Transport: tr},
		logger:     zap.NewNop(),
	}
	resp, err := client.Get("/foo")
	require.NoError(t, err)
	require.NotNil(t, resp)
}

func TestErrOnRead(t *testing.T) {
	tr := &fakeRoundTripper{errOnRead: true}
	baseURL := "http://localhost:9876"
	client := &clientImpl{
		baseURL:    baseURL,
		httpClient: http.Client{Transport: tr},
		logger:     zap.NewNop(),
	}
	resp, err := client.Get("/foo")
	require.Error(t, err)
	require.Nil(t, resp)
}

func TestErrCode(t *testing.T) {
	tr := &fakeRoundTripper{errCode: true}
	baseURL := "http://localhost:9876"
	client := &clientImpl{
		baseURL:    baseURL,
		httpClient: http.Client{Transport: tr},
		logger:     zap.NewNop(),
	}
	resp, err := client.Get("/foo")
	require.Error(t, err)
	require.Nil(t, resp)
}

var _ http.RoundTripper = (*fakeRoundTripper)(nil)

type fakeRoundTripper struct {
	closed     bool
	header     http.Header
	method     string
	url        string
	failOnRT   bool
	errOnClose bool
	errOnRead  bool
	errCode    bool
}

func (f *fakeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.failOnRT {
		return nil, errors.New("failOnRT == true")
	}
	f.header = req.Header
	f.method = req.Method
	f.url = req.URL.String()
	var reader io.Reader
	if f.errOnRead {
		reader = &failingReader{}
	} else {
		reader = strings.NewReader("hello")
	}
	statusCode := 200
	if f.errCode {
		statusCode = 503
	}
	return &http.Response{
		StatusCode: statusCode,
		Body: &fakeReadCloser{
			Reader: reader,
			onClose: func() error {
				f.closed = true
				if f.errOnClose {
					return errors.New("")
				}
				return nil
			},
		},
	}, nil
}

var _ io.Reader = (*failingReader)(nil)

type failingReader struct{}

func (*failingReader) Read([]byte) (n int, err error) {
	return 0, errors.New("")
}

var _ io.ReadCloser = (*fakeReadCloser)(nil)

type fakeReadCloser struct {
	io.Reader
	onClose func() error
}

func (f *fakeReadCloser) Close() error {
	return f.onClose()
}

func TestGetWithContextCanceled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := &clientImpl{
		baseURL:    server.URL,
		httpClient: http.Client{},
		logger:     zap.NewNop(),
	}
	_, err := client.GetWithContext(ctx, "/foo")
	require.ErrorIs(t, err, context.Canceled)
}

func TestGetWithContextDeadlineInterruptsStalledRequest(t *testing.T) {
	released := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// Simulate a kubelet that accepts the connection and never answers until the client goes away.
		<-r.Context().Done()
		close(released)
	}))
	defer server.Close()

	client := &clientImpl{
		baseURL:    server.URL,
		httpClient: http.Client{},
		logger:     zap.NewNop(),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client.GetWithContext(ctx, "/pods")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 5*time.Second)
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("server handler was not released after client cancellation")
	}
}

func TestClientWithTelemetrySettings(t *testing.T) {
	cert, err := tls.LoadX509KeyPair(certPath, keyFile)
	require.NoError(t, err)
	newServer := func(t *testing.T, useTLS bool) *httptest.Server {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("OK"))
		}))
		if useTLS {
			server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
			server.StartTLS()
		} else {
			server.Start()
		}
		t.Cleanup(server.Close)
		return server
	}

	for _, tt := range testClientProviders {
		t.Run(tt.name, func(t *testing.T) {
			server := newServer(t, tt.useTLS)

			reader := sdkmetric.NewManualReader()
			mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			spans := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
			set := componenttest.NewNopTelemetrySettings()
			set.MeterProvider = mp
			set.TracerProvider = tp

			client, err := tt.provider(t, server.Listener.Addr().String(), WithTelemetrySettings(set)).BuildClient()
			require.NoError(t, err)

			ctx, parent := tp.Tracer("test").Start(t.Context(), "scrape")
			resp, err := client.(ContextClient).GetWithContext(ctx, "/pods")
			parent.End()
			require.NoError(t, err)
			require.Equal(t, []byte("OK"), resp)

			var rm metricdata.ResourceMetrics
			require.NoError(t, reader.Collect(t.Context(), &rm))
			var names []string
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					names = append(names, m.Name)
				}
			}
			assert.Contains(t, names, "http.client.request.duration")

			ended := spans.Ended()
			require.Len(t, ended, 2)
			// The HTTP client span ends first and is a child of the caller's span.
			assert.Equal(t, parent.SpanContext().SpanID(), ended[0].Parent().SpanID())
			assert.Equal(t, parent.SpanContext().TraceID(), ended[0].SpanContext().TraceID())
			// Span name uses the kubelet-relative path for all auth types,
			// including kubeConfig where the URL goes through the API server proxy.
			assert.Equal(t, "GET /pods", ended[0].Name())
		})
	}
}

func TestClientWithoutTelemetrySettings(t *testing.T) {
	tests := []struct {
		name string
		opts []ClientProviderOption
	}{
		{
			name: "no option",
		},
		{
			name: "missing tracer provider",
			opts: []ClientProviderOption{WithTelemetrySettings(component.TelemetrySettings{
				MeterProvider: sdkmetric.NewMeterProvider(),
			})},
		},
		{
			name: "missing meter provider",
			opts: []ClientProviderOption{WithTelemetrySettings(component.TelemetrySettings{
				TracerProvider: sdktrace.NewTracerProvider(),
			})},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := NewClientProvider("localhost:10255", &ClientConfig{
				APIConfig: k8sconfig.APIConfig{AuthType: k8sconfig.AuthTypeNone},
			}, zap.NewNop(), tt.opts...)
			require.NoError(t, err)
			client, err := p.BuildClient()
			require.NoError(t, err)
			assert.IsType(t, &http.Transport{}, client.(*clientImpl).httpClient.Transport)
		})
	}
}

func TestDefaultTransport(t *testing.T) {
	tests := []struct {
		name      string
		transport http.RoundTripper
		wantClone bool
	}{
		{name: "standard transport", transport: http.DefaultTransport, wantClone: true},
		{name: "custom round tripper", transport: &fakeRoundTripper{}},
		{name: "nil", transport: nil},
		{name: "typed nil", transport: (*http.Transport)(nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orig := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = orig })
			http.DefaultTransport = tt.transport

			tr := defaultTransport()
			require.NotNil(t, tr)
			assert.NotNil(t, tr.Proxy)
			if tt.wantClone {
				assert.NotSame(t, orig, tr)
				assert.Equal(t, orig.(*http.Transport).TLSHandshakeTimeout, tr.TLSHandshakeTimeout)
			}
		})
	}
}
