// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package simpleprometheusreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/simpleprometheusreceiver"

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"

	configutil "github.com/prometheus/common/config"
	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/config"
	"github.com/prometheus/prometheus/discovery"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
	"go.uber.org/zap"
	"k8s.io/client-go/rest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/simpleprometheusreceiver/internal/metadata"
)

// inClusterConfig is a seam so tests can stub the in-cluster Kubernetes config.
var inClusterConfig = rest.InClusterConfig

type prometheusReceiverWrapper struct {
	params             receiver.Settings
	config             *Config
	consumer           consumer.Metrics
	prometheusReceiver receiver.Metrics
}

// newPrometheusReceiverWrapper returns a prometheusReceiverWrapper
func newPrometheusReceiverWrapper(params receiver.Settings, cfg *Config, consumer consumer.Metrics) *prometheusReceiverWrapper {
	return &prometheusReceiverWrapper{params: params, config: cfg, consumer: consumer}
}

// Start creates and starts the prometheus receiver.
func (prw *prometheusReceiverWrapper) Start(ctx context.Context, host component.Host) error {
	pFactory := prometheusreceiver.NewFactory()

	pConfig, err := getPrometheusConfig(prw.config, prw.params.Logger)
	if err != nil {
		return fmt.Errorf("failed to create prometheus receiver config: %w", err)
	}

	params := receiver.Settings{
		ID:                component.NewIDWithName(pFactory.Type(), prw.params.ID.String()),
		TelemetrySettings: prw.params.TelemetrySettings,
		BuildInfo:         prw.params.BuildInfo,
	}
	pr, err := pFactory.CreateMetrics(ctx, params, pConfig, prw.consumer)
	if err != nil {
		return fmt.Errorf("failed to create prometheus receiver: %w", err)
	}

	prw.prometheusReceiver = pr
	return prw.prometheusReceiver.Start(ctx, host)
}

func getPrometheusConfig(cfg *Config, logger *zap.Logger) (*prometheusreceiver.Config, error) {
	var bearerTokenFile string
	if cfg.UseServiceAccount {
		restConfig, err := inClusterConfig()
		if err != nil {
			return nil, err
		}
		if restConfig.BearerToken == "" {
			return nil, errors.New("bearer token was empty")
		}
		// Pass the token file rather than the token so Prometheus re-reads it
		// on each scrape and picks up rotated service account tokens.
		bearerTokenFile = restConfig.BearerTokenFile
	}

	out := &prometheusreceiver.Config{}
	// Start from the Prometheus defaults: the prometheus receiver round-trips this
	// config through YAML, so zero values would replace them.
	httpConfig := configutil.DefaultHTTPClientConfig

	scheme := "http"

	tlsConfig, err := cfg.ClientConfig.TLS.LoadTLSConfig(context.Background())
	if err != nil {
		return nil, fmt.Errorf("tls config is not valid: %w", err)
	}
	if tlsConfig != nil {
		scheme = "https"
		httpConfig.TLSConfig = configutil.TLSConfig{
			CA:                 string(cfg.ClientConfig.TLS.CAPem),
			Cert:               string(cfg.ClientConfig.TLS.CertPem),
			Key:                configutil.Secret(cfg.ClientConfig.TLS.KeyPem),
			CAFile:             cfg.ClientConfig.TLS.CAFile,
			CertFile:           cfg.ClientConfig.TLS.CertFile,
			KeyFile:            cfg.ClientConfig.TLS.KeyFile,
			ServerName:         cfg.ClientConfig.TLS.ServerName,
			InsecureSkipVerify: cfg.ClientConfig.TLS.InsecureSkipVerify,
			// Forward the resolved versions so the defaults match other collector
			// HTTP clients. An unset max_version stays 0, meaning the newest version.
			MinVersion: configutil.TLSVersion(tlsConfig.MinVersion),
			MaxVersion: configutil.TLSVersion(tlsConfig.MaxVersion),
		}
		if keys := unsupportedTLSSettings(cfg.ClientConfig.TLS); len(keys) > 0 {
			logger.Warn("tls settings have no equivalent in the prometheus scrape config and are ignored",
				zap.Strings("settings", keys))
		}
	} else if keys := ignoredHTTPTLSSettings(cfg.ClientConfig.TLS); len(keys) > 0 {
		logger.Warn("tls settings are ignored because the target is scraped over http; set tls insecure to false to scrape over https",
			zap.Strings("settings", keys))
	}

	if keys := unsupportedHTTPSettings(cfg.ClientConfig); len(keys) > 0 {
		logger.Debug("http client settings are not applied to the prometheus scrape and are ignored",
			zap.Strings("settings", keys))
	}

	if bearerTokenFile != "" {
		httpConfig.Authorization = &configutil.Authorization{
			Type:            "Bearer",
			CredentialsFile: bearerTokenFile,
		}
	}

	if len(cfg.ClientConfig.Headers) > 0 {
		headers := make(map[string]configutil.Header, len(cfg.ClientConfig.Headers))
		for _, header := range cfg.ClientConfig.Headers {
			headers[header.Name] = configutil.Header{Secrets: []configutil.Secret{configutil.Secret(header.Value)}}
		}
		httpConfig.HTTPHeaders = &configutil.Headers{Headers: headers}
	}

	if cfg.ClientConfig.ProxyURL != "" {
		proxyURL, err := url.ParseRequestURI(cfg.ClientConfig.ProxyURL)
		if err != nil {
			return nil, fmt.Errorf("proxy_url is not valid: %w", err)
		}
		httpConfig.ProxyURL = configutil.URL{URL: proxyURL}
	}

	labels := make(model.LabelSet, len(cfg.Labels)+1)
	for k, v := range cfg.Labels {
		labels[model.LabelName(k)] = model.LabelValue(v)
	}

	jobName := cfg.JobName
	if jobName == "" {
		jobName = fmt.Sprintf("%s/%s", metadata.Type, cfg.ClientConfig.Endpoint)
	}
	// Prometheus rejects a scrape timeout greater than the scrape interval, so
	// cap the configured timeout at the interval. An unset timeout keeps the
	// scrape timeout equal to the interval.
	scrapeTimeout := cfg.CollectionInterval
	if timeout := cfg.ClientConfig.Timeout; timeout > 0 {
		if timeout > cfg.CollectionInterval {
			logger.Warn("timeout is greater than collection_interval; using collection_interval as the scrape timeout",
				zap.Duration("timeout", timeout),
				zap.Duration("collection_interval", cfg.CollectionInterval))
		} else {
			scrapeTimeout = timeout
		}
	}

	scrapeConfig := new(config.ScrapeConfig)
	*scrapeConfig = config.DefaultScrapeConfig
	scrapeConfig.ScrapeInterval = model.Duration(cfg.CollectionInterval)
	scrapeConfig.ScrapeTimeout = model.Duration(scrapeTimeout)
	scrapeConfig.JobName = jobName
	scrapeConfig.Scheme = scheme
	scrapeConfig.MetricsPath = cfg.MetricsPath
	scrapeConfig.Params = cfg.Params
	scrapeConfig.BodySizeLimit = cfg.BodySizeLimit
	scrapeConfig.SampleLimit = cfg.SampleLimit
	// Match the prometheus receiver, which sets this in PromConfig.Validate.
	scrapeConfig.ScrapeFallbackProtocol = config.PrometheusText0_0_4
	scrapeConfig.ServiceDiscoveryConfigs = discovery.Configs{
		discovery.StaticConfig{
			{
				Targets: []model.LabelSet{{model.AddressLabel: model.LabelValue(cfg.ClientConfig.Endpoint)}},
				Labels:  labels,
			},
		},
	}

	scrapeConfig.HTTPClientConfig = httpConfig
	out.PrometheusConfig = &prometheusreceiver.PromConfig{
		GlobalConfig: config.DefaultGlobalConfig,
		ScrapeConfigs: []*config.ScrapeConfig{
			scrapeConfig,
		},
	}

	return out, nil
}

// unsupportedTLSSettings returns the keys of the set tls settings that the
// prometheus scrape config cannot express.
func unsupportedTLSSettings(tls configtls.ClientConfig) []string {
	var keys []string
	if len(tls.CipherSuites) > 0 {
		keys = append(keys, "cipher_suites")
	}
	// include_insecure_cipher_suites only widens the cipher_suites choices.
	if tls.IncludeInsecureCipherSuites && len(tls.CipherSuites) > 0 {
		keys = append(keys, "include_insecure_cipher_suites")
	}
	if len(tls.CurvePreferences) > 0 {
		keys = append(keys, "curve_preferences")
	}
	// Without a CA the prometheus client already uses the system pool.
	if tls.IncludeSystemCACertsPool && (tls.CAFile != "" || len(tls.CAPem) > 0) {
		keys = append(keys, "include_system_ca_certs_pool")
	}
	// The prometheus client cannot use a TPM-backed key. reload_interval is not
	// listed because the prometheus client re-reads changed files on its own.
	if tls.TPMConfig.Enabled {
		keys = append(keys, "tpm")
	}
	return keys
}

// unsupportedHTTPSettings returns the keys of the http client settings that are
// set to a non-default value but not applied to the prometheus scrape. The tls
// settings are checked by unsupportedTLSSettings.
func unsupportedHTTPSettings(cc confighttp.ClientConfig) []string {
	defaults := confighttp.NewDefaultClientConfig()
	var keys []string
	if cc.DialerMiddleware.HasValue() {
		keys = append(keys, "dialer_middleware")
	}
	if cc.ReadBufferSize != 0 {
		keys = append(keys, "read_buffer_size")
	}
	if cc.WriteBufferSize != 0 {
		keys = append(keys, "write_buffer_size")
	}
	if cc.Auth.HasValue() {
		keys = append(keys, "auth")
	}
	if cc.Compression.IsCompressed() {
		keys = append(keys, "compression")
	}
	if cc.CompressionParams != defaults.CompressionParams {
		keys = append(keys, "compression_params")
	}
	if cc.MaxConnsPerHost != 0 {
		keys = append(keys, "max_conns_per_host")
	}
	if cc.HTTP2ReadIdleTimeout != 0 {
		keys = append(keys, "http2_read_idle_timeout")
	}
	if cc.HTTP2PingTimeout != 0 {
		keys = append(keys, "http2_ping_timeout")
	}
	if cc.Cookies.HasValue() {
		keys = append(keys, "cookies")
	}
	// The scrape body size is limited with body_size_limit instead.
	if cc.ResponseBody.HasValue() {
		keys = append(keys, "response_body")
	}
	if cc.ForceAttemptHTTP2 != defaults.ForceAttemptHTTP2 {
		keys = append(keys, "force_attempt_http2")
	}
	if len(cc.Middlewares) > 0 {
		keys = append(keys, "middlewares")
	}
	// The default keeps keep-alives enabled; disabling them or changing their
	// limits has no effect on the prometheus client.
	if cc.Keepalive.HasValue() != defaults.Keepalive.HasValue() ||
		(cc.Keepalive.HasValue() && *cc.Keepalive.Get() != *defaults.Keepalive.Get()) {
		keys = append(keys, "keepalive")
	}
	return keys
}

// ignoredHTTPTLSSettings returns the keys of the tls settings that differ from
// their defaults. It is used when the target is scraped over http, where no
// tls setting is used. insecure is not returned because it selects the scheme.
func ignoredHTTPTLSSettings(tls configtls.ClientConfig) []string {
	// A disabled tpm block has no effect, so it is not reported, as in
	// unsupportedTLSSettings.
	if !tls.TPMConfig.Enabled {
		tls.TPMConfig = configtls.NewDefaultClientConfig().TPMConfig
	}
	return changedSettings(reflect.ValueOf(tls), reflect.ValueOf(configtls.NewDefaultClientConfig()), "insecure")
}

// changedSettings returns the mapstructure keys of the exported fields of the
// struct value v that differ from def, flattening squashed fields. An empty
// slice or map is treated as equal to a nil one.
func changedSettings(v, def reflect.Value, skip string) []string {
	var keys []string
	for i := range v.NumField() {
		field := v.Type().Field(i)
		name, opts, _ := strings.Cut(field.Tag.Get("mapstructure"), ",")
		if strings.Contains(opts, "squash") {
			keys = append(keys, changedSettings(v.Field(i), def.Field(i), skip)...)
			continue
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		if name == skip {
			continue
		}
		fv, dv := v.Field(i), def.Field(i)
		if (fv.Kind() == reflect.Slice || fv.Kind() == reflect.Map) && fv.Len() == 0 && dv.Len() == 0 {
			continue
		}
		if !reflect.DeepEqual(fv.Interface(), dv.Interface()) {
			keys = append(keys, name)
		}
	}
	return keys
}

// Shutdown stops the underlying Prometheus receiver.
func (prw *prometheusReceiverWrapper) Shutdown(ctx context.Context) error {
	if prw.prometheusReceiver == nil {
		return nil
	}
	return prw.prometheusReceiver.Shutdown(ctx)
}
