// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package signingprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/signingprocessor"

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"

	openbao "github.com/openbao/openbao/api/v2"
)

const defaultBaoMountPath = "secret"

type baoKeyMaterialProvider struct {
	baseKeyMaterialProvider
}

// newBaoKeyMaterialProvider reads key material from an OpenBao (or Vault-compatible)
// KV v2 secret. For asymmetric algorithms the secret must contain the fields named by
// cfg.Certificate and cfg.PrivateKey (PEM-encoded strings). For HMAC-SHA256 it must
// contain the field named by cfg.HMACKey (base64-encoded bytes).
func newBaoKeyMaterialProvider(ctx context.Context, cfg *BaoKeyConfig) (KeyMaterialProvider, error) {
	return newBaoKeyMaterialProviderWithAddress(ctx, cfg, "")
}

// newBaoKeyMaterialProviderWithAddress is like newBaoKeyMaterialProvider but accepts
// an explicit server address override (used in tests).
func newBaoKeyMaterialProviderWithAddress(ctx context.Context, cfg *BaoKeyConfig, addressOverride string) (KeyMaterialProvider, error) {
	clientCfg := openbao.DefaultConfig()
	clientCfg.MaxRetries = 0
	switch {
	case addressOverride != "":
		clientCfg.Address = addressOverride
	case cfg.Address != "":
		clientCfg.Address = cfg.Address
	}

	client, err := openbao.NewClient(clientCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create openbao client: %w", err)
	}
	if cfg.Token != "" {
		client.SetToken(string(cfg.Token))
	}

	mountPath := cfg.MountPath
	if mountPath == "" {
		mountPath = defaultBaoMountPath
	}

	kvSecret, err := client.KVv2(mountPath).Get(ctx, cfg.SecretPath)
	if err != nil {
		err = fmt.Errorf("failed to read KV v2 secret at %q (mount: %q): %w", cfg.SecretPath, mountPath, err)
		if isTransientBaoError(err) {
			err = markTransient(err)
		}
		return nil, err
	}
	if kvSecret == nil || kvSecret.Data == nil {
		return nil, fmt.Errorf("KV v2 secret at %q (mount: %q) is empty or does not exist", cfg.SecretPath, mountPath)
	}

	// HMAC mode: load only the symmetric key field
	if cfg.HMACKey != "" {
		raw, hmacErr := secretField(kvSecret.Data, cfg.HMACKey)
		if hmacErr != nil {
			return nil, fmt.Errorf("HMAC key field %q in secret %q: %w", cfg.HMACKey, cfg.SecretPath, hmacErr)
		}
		key, hmacErr := base64.StdEncoding.DecodeString(raw)
		if hmacErr != nil {
			return nil, fmt.Errorf("HMAC key field %q in secret %q: content must be standard base64-encoded: %w", cfg.HMACKey, cfg.SecretPath, hmacErr)
		}
		if len(key) == 0 {
			return nil, fmt.Errorf("HMAC key field %q in secret %q is empty after base64 decoding", cfg.HMACKey, cfg.SecretPath)
		}
		return &baoKeyMaterialProvider{baseKeyMaterialProvider{hmacKey: key}}, nil
	}

	// Asymmetric mode: load cert + private key fields
	certPEM, err := secretField(kvSecret.Data, cfg.Certificate)
	if err != nil {
		return nil, fmt.Errorf("certificate field %q in secret %q: %w", cfg.Certificate, cfg.SecretPath, err)
	}
	keyPEM, err := secretField(kvSecret.Data, cfg.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("key field %q in secret %q: %w", cfg.PrivateKey, cfg.SecretPath, err)
	}

	certBytes := decodeIfBase64(normalizeLineEndings([]byte(certPEM)))
	keyBytes := decodeIfBase64(normalizeLineEndings([]byte(keyPEM)))

	reader, err := parseCertificateData(certBytes, keyBytes)
	if err != nil {
		return nil, err
	}
	return &baoKeyMaterialProvider{baseKeyMaterialProvider{reader: reader}}, nil
}

// isTransientBaoError reports whether a failed read may succeed on a later
// attempt: network failures, and server responses that signal an overloaded,
// unavailable (e.g. sealed or standby) or lagging server. Authorization
// failures, missing secrets and other client errors are permanent.
func isTransientBaoError(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if respErr, ok := errors.AsType[*openbao.ResponseError](err); ok {
		switch respErr.StatusCode {
		case http.StatusPreconditionFailed,
			http.StatusTooManyRequests,
			http.StatusInternalServerError,
			http.StatusBadGateway,
			http.StatusServiceUnavailable,
			http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	var netErr net.Error
	return errors.As(err, &netErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func secretField(data map[string]any, field string) (string, error) {
	raw, ok := data[field]
	if !ok {
		return "", errors.New("field not found in secret data")
	}
	s, ok := raw.(string)
	if !ok {
		return "", errors.New("field value is not a string")
	}
	if s == "" {
		return "", errors.New("field value is empty")
	}
	return s, nil
}
