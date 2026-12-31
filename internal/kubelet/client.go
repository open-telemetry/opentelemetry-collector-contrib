// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/kubelet"

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.uber.org/zap"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/transport"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/sanitize"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
)

const (
	svcAcctCACertPath   = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	svcAcctTokenPath    = "/var/run/secrets/kubernetes.io/serviceaccount/token" // #nosec
	defaultSecurePort   = "10250"
	defaultReadOnlyPort = "10255"
)

type Client interface {
	Get(path string) ([]byte, error)
}

// ContextClient is implemented by clients whose requests can be canceled or
// bounded through a context. Callers that need cancellation should type-assert
// the Client returned by a ClientProvider to this interface.
type ContextClient interface {
	Client
	GetWithContext(ctx context.Context, path string) ([]byte, error)
}

var _ ContextClient = (*clientImpl)(nil)

// ClientProviderOption configures optional behavior of a ClientProvider.
type ClientProviderOption func(*clientProviderOptions)

type clientProviderOptions struct {
	telemetry *component.TelemetrySettings
}

// WithTelemetrySettings instruments the HTTP transport of the built clients
// with otelhttp, using the tracer and meter providers from set. This emits
// spans and HTTP client metrics (for example http.client.request.duration)
// for every request made to the kubelet.
func WithTelemetrySettings(set component.TelemetrySettings) ClientProviderOption {
	return func(o *clientProviderOptions) {
		o.telemetry = &set
	}
}

// instrument wraps rt with otelhttp if telemetry settings were provided.
func (o clientProviderOptions) instrument(rt http.RoundTripper) http.RoundTripper {
	if o.telemetry == nil || o.telemetry.TracerProvider == nil || o.telemetry.MeterProvider == nil {
		return rt
	}
	return otelhttp.NewTransport(rt,
		otelhttp.WithTracerProvider(o.telemetry.TracerProvider),
		otelhttp.WithMeterProvider(o.telemetry.MeterProvider),
		otelhttp.WithSpanNameFormatter(spanName),
	)
}

// requestPathKey carries the kubelet-relative request path (for example
// "/pods") in the request context, so span names stay low-cardinality even
// when the request goes through the API server proxy
// (/api/v1/nodes/<node>/proxy/...).
type requestPathKey struct{}

func spanName(_ string, r *http.Request) string {
	if p, ok := r.Context().Value(requestPathKey{}).(string); ok {
		return r.Method + " " + p
	}
	return r.Method + " " + r.URL.Path
}

func NewClientProvider(endpoint string, cfg *ClientConfig, logger *zap.Logger, opts ...ClientProviderOption) (ClientProvider, error) {
	var o clientProviderOptions
	for _, opt := range opts {
		opt(&o)
	}
	switch cfg.AuthType {
	case k8sconfig.AuthTypeTLS:
		return &tlsClientProvider{
			endpoint: endpoint,
			cfg:      cfg,
			logger:   logger,
			opts:     o,
		}, nil
	case k8sconfig.AuthTypeServiceAccount:
		return &saClientProvider{
			endpoint:   endpoint,
			caCertPath: svcAcctCACertPath,
			cfg:        cfg,
			tokenPath:  svcAcctTokenPath,
			logger:     logger,
			opts:       o,
		}, nil
	case k8sconfig.AuthTypeNone:
		return &readOnlyClientProvider{
			endpoint: endpoint,
			logger:   logger,
			opts:     o,
		}, nil
	case k8sconfig.AuthTypeKubeConfig:
		return &kubeConfigClientProvider{
			endpoint: endpoint,
			cfg:      cfg,
			logger:   logger,
			opts:     o,
		}, nil
	default:
		return nil, fmt.Errorf("AuthType [%s] not supported", cfg.AuthType)
	}
}

type ClientProvider interface {
	BuildClient() (Client, error)
}

type kubeConfigClientProvider struct {
	endpoint string
	cfg      *ClientConfig
	logger   *zap.Logger
	opts     clientProviderOptions
}

func (p *kubeConfigClientProvider) BuildClient() (Client, error) {
	authConf, err := k8sconfig.CreateRestConfig(p.cfg.APIConfig)
	if err != nil {
		return nil, err
	}
	if p.cfg.InsecureSkipVerify {
		// Override InsecureSkipVerify from kubeconfig
		authConf.CAFile = ""
		authConf.CAData = nil
		authConf.Insecure = true
	}

	client, err := rest.HTTPClientFor(authConf)
	if err != nil {
		return nil, err
	}

	joinPath, err := url.JoinPath(authConf.Host, "/api/v1/nodes/", p.endpoint, "/proxy/") // #nosec G125
	if err != nil {
		return nil, err
	}
	// rest.HTTPClientFor may return http.DefaultClient, so work on a copy.
	httpClient := *client
	httpClient.Transport = p.opts.instrument(httpClient.Transport)
	httpClient.CheckRedirect = doNotFollowRedirects
	return &clientImpl{
		baseURL:    joinPath,
		httpClient: httpClient,
		tok:        nil,
		logger:     p.logger,
	}, nil
}

type readOnlyClientProvider struct {
	endpoint string
	logger   *zap.Logger
	opts     clientProviderOptions
}

func (p *readOnlyClientProvider) BuildClient() (Client, error) {
	tr := defaultTransport()
	endpoint, err := buildEndpoint(p.endpoint, false, p.logger)
	if err != nil {
		return nil, err
	}
	return &clientImpl{
		baseURL:    endpoint,
		httpClient: http.Client{Transport: p.opts.instrument(tr), CheckRedirect: doNotFollowRedirects},
		tok:        nil,
		logger:     p.logger,
	}, nil
}

type tlsClientProvider struct {
	endpoint string
	cfg      *ClientConfig
	logger   *zap.Logger
	opts     clientProviderOptions
}

func (p *tlsClientProvider) BuildClient() (Client, error) {
	rootCAs, err := systemCertPoolPlusPath(p.cfg.CAFile)
	if err != nil {
		return nil, err
	}
	clientCert, err := tls.LoadX509KeyPair(p.cfg.CertFile, p.cfg.KeyFile)
	if err != nil {
		return nil, err
	}
	client, err := defaultTLSClient(
		p.endpoint,
		p.cfg.InsecureSkipVerify,
		rootCAs,
		[]tls.Certificate{clientCert},
		nil,
		p.logger,
	)
	if err != nil {
		return nil, err
	}
	client.httpClient.Transport = p.opts.instrument(client.httpClient.Transport)
	return client, nil
}

type saClientProvider struct {
	endpoint   string
	caCertPath string
	cfg        *ClientConfig
	tokenPath  string
	logger     *zap.Logger
	opts       clientProviderOptions
}

func (p *saClientProvider) BuildClient() (Client, error) {
	caCertPath := p.caCertPath
	if p.cfg.CAFile != "" {
		caCertPath = p.cfg.CAFile
	}
	rootCAs, err := systemCertPoolPlusPath(caCertPath)
	if err != nil {
		return nil, err
	}
	tok, err := os.ReadFile(p.tokenPath)
	if err != nil {
		return nil, fmt.Errorf("unable to read token file %s: %w", p.tokenPath, err)
	}
	tr := defaultTransport()
	tr.TLSClientConfig = &tls.Config{
		RootCAs:            rootCAs,
		InsecureSkipVerify: p.cfg.InsecureSkipVerify,
	}
	endpoint, err := buildEndpoint(p.endpoint, true, p.logger)
	if err != nil {
		return nil, err
	}
	rt, err := transport.NewBearerAuthWithRefreshRoundTripper(string(tok), p.tokenPath, tr)
	if err != nil {
		return nil, err
	}

	return &clientImpl{
		baseURL: endpoint,
		httpClient: http.Client{
			Transport:     p.opts.instrument(rt),
			CheckRedirect: doNotFollowRedirects,
		},
		tok:    nil,
		logger: p.logger,
	}, nil
}

func defaultTLSClient(
	endpoint string,
	insecureSkipVerify bool,
	rootCAs *x509.CertPool,
	certificates []tls.Certificate,
	tok []byte,
	logger *zap.Logger,
) (*clientImpl, error) {
	tr := defaultTransport()
	tr.TLSClientConfig = &tls.Config{
		RootCAs:            rootCAs,
		Certificates:       certificates,
		InsecureSkipVerify: insecureSkipVerify,
	}
	endpoint, err := buildEndpoint(endpoint, true, logger)
	if err != nil {
		return nil, err
	}
	return &clientImpl{
		baseURL:    endpoint,
		httpClient: http.Client{Transport: tr, CheckRedirect: doNotFollowRedirects},
		tok:        tok,
		logger:     logger,
	}, nil
}

// buildEndpoint builds a kubelet endpoint based on value provided by user and whether secure or read-only endpoint
// should be used.
func buildEndpoint(endpoint string, useSecurePort bool, logger *zap.Logger) (string, error) {
	if endpoint == "" {
		// This will work if hostNetwork is turned on, in which case the pod has access
		// to the node's loopback device.
		// https://kubernetes.io/docs/concepts/policy/pod-security-policy/#host-namespaces
		host, err := os.Hostname()
		if err != nil {
			return "", fmt.Errorf("unable to get hostname for default endpoint: %w", err)
		}

		if useSecurePort {
			endpoint = fmt.Sprintf("https://%s:%s", host, defaultSecurePort)
		} else {
			endpoint = fmt.Sprintf("http://%s:%s", host, defaultReadOnlyPort)
		}
		logger.Warn("Kubelet endpoint not defined, using default endpoint " + endpoint)
		return endpoint, nil
	}

	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		if useSecurePort {
			return "https://" + endpoint, nil
		}
		return "http://" + endpoint, nil
	}

	return endpoint, nil
}

func defaultTransport() *http.Transport {
	return http.DefaultTransport.(*http.Transport).Clone()
}

// doNotFollowRedirects is the redirect policy of every client built in this
// package. The kubelet answers /pods and /stats/summary directly, so a redirect
// is returned to the caller and reported as a failed request instead.
func doNotFollowRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// clientImpl

var _ Client = (*clientImpl)(nil)

type clientImpl struct {
	baseURL    string
	httpClient http.Client
	logger     *zap.Logger
	tok        []byte
}

// maxResponseSize bounds a kubelet reply such as /stats/summary or /pods.
const maxResponseSize = 64 << 20

func (c *clientImpl) Get(path string) ([]byte, error) {
	return c.GetWithContext(context.Background(), path)
}

// GetWithContext performs a GET request against the kubelet. The request is
// canceled when ctx is done, so callers can bound how long a stalled kubelet
// connection blocks them.
func (c *clientImpl) GetWithContext(ctx context.Context, path string) ([]byte, error) {
	req, err := c.buildReq(ctx, path)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		closeErr := resp.Body.Close()
		if closeErr != nil {
			c.logger.Warn("failed to close response body", zap.Error(closeErr))
		}
	}()

	body, err := boundedio.ReadAll(resp.Body, maxResponseSize)
	if err != nil {
		return nil, fmt.Errorf("failed to read Kubelet response body: %w", err)
	}

	if isRedirect(resp.StatusCode) {
		return nil, fmt.Errorf("kubelet request GET %s failed - %q, redirects are not followed (Location: %q)",
			sanitize.URL(req.URL), resp.Status, sanitize.String(resp.Header.Get("Location")))
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("kubelet request GET %s failed - %q, response: %q",
			sanitize.URL(req.URL), resp.Status, string(body))
	}

	return body, nil
}

func isRedirect(statusCode int) bool {
	return statusCode >= http.StatusMultipleChoices && statusCode < http.StatusBadRequest
}

func (c *clientImpl) buildReq(ctx context.Context, p string) (*http.Request, error) {
	reqURL, err := url.JoinPath(c.baseURL, p) // #nosec G125
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, requestPathKey{}, "/"+strings.TrimPrefix(p, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.tok != nil {
		req.Header.Set("Authorization", fmt.Sprintf("bearer %s", c.tok))
	}
	return req, nil
}
