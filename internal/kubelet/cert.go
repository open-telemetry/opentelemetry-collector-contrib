// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/kubelet"

import (
	"context"
	"crypto/tls"
	"errors"
	"runtime"

	"go.opentelemetry.io/collector/config/configtls"
)

func loadKubeletTLSConfig(cfg *ClientConfig, fallbackCAFile string, requireClientCert bool) (*tls.Config, error) {
	tlsCfg := cfg.Config
	if tlsCfg.CAFile == "" && len(tlsCfg.CAPem) == 0 {
		if fallbackCAFile == "" {
			return nil, errors.New("kubelet TLS requires a CA certificate (ca_file or ca_pem)")
		}
		tlsCfg.CAFile = fallbackCAFile
	}
	if requireClientCert {
		hasCert := tlsCfg.CertFile != "" || len(tlsCfg.CertPem) != 0
		hasKey := tlsCfg.KeyFile != "" || len(tlsCfg.KeyPem) != 0
		if !hasCert && !hasKey {
			return nil, errors.New("kubelet TLS auth requires a client certificate and key (cert_file/cert_pem and key_file/key_pem)")
		}
	}
	if runtime.GOOS != "windows" {
		tlsCfg.IncludeSystemCACertsPool = true
	}

	loaded, err := configtls.ClientConfig{
		Config:             tlsCfg,
		InsecureSkipVerify: cfg.InsecureSkipVerify,
	}.LoadTLSConfig(context.Background())
	if err != nil {
		return nil, err
	}

	// Preserve previous kubelet defaults: crypto/tls curve and min-version
	// defaults rather than LoadTLSConfig's explicit lists / TLS 1.2 floor.
	if len(cfg.CurvePreferences) == 0 {
		loaded.CurvePreferences = nil
	}
	if cfg.MinVersion == "" {
		loaded.MinVersion = 0
	}
	return loaded, nil
}
