// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package verifyprocessor

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	openbao "github.com/openbao/openbao/api/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/confmap/confmaptest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func fastRetryConfig() configretry.BackOffConfig {
	return configretry.BackOffConfig{
		Enabled:         true,
		InitialInterval: time.Millisecond,
		MaxInterval:     5 * time.Millisecond,
		MaxElapsedTime:  5 * time.Second,
		Multiplier:      1.5,
	}
}

func testProvider() KeyMaterialProvider {
	return &baseKeyMaterialProvider{hmacKey: []byte("key")}
}

func TestLoadWithRetrySucceedsAfterTransientFailures(t *testing.T) {
	var calls atomic.Int32
	provider, err := loadWithRetry(t.Context(), fastRetryConfig(), zap.NewNop(), "test",
		func(context.Context) (KeyMaterialProvider, error) {
			if calls.Add(1) < 3 {
				return nil, markTransient(errors.New("server unavailable"))
			}
			return testProvider(), nil
		})
	require.NoError(t, err)
	require.NotNil(t, provider)
	assert.EqualValues(t, 3, calls.Load())
}

func TestLoadWithRetryDoesNotRetryPermanentErrors(t *testing.T) {
	var calls atomic.Int32
	_, err := loadWithRetry(t.Context(), fastRetryConfig(), zap.NewNop(), "test",
		func(context.Context) (KeyMaterialProvider, error) {
			calls.Add(1)
			return nil, errors.New("permission denied")
		})
	require.EqualError(t, err, "permission denied")
	assert.EqualValues(t, 1, calls.Load())
}

func TestLoadWithRetryDisabledRunsOnce(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.Enabled = false
	var calls atomic.Int32
	_, err := loadWithRetry(t.Context(), cfg, zap.NewNop(), "test",
		func(context.Context) (KeyMaterialProvider, error) {
			calls.Add(1)
			return nil, markTransient(errors.New("server unavailable"))
		})
	require.EqualError(t, err, "server unavailable")
	assert.EqualValues(t, 1, calls.Load())
}

func TestLoadWithRetryGivesUpAfterMaxElapsedTime(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.MaxElapsedTime = 50 * time.Millisecond
	var calls atomic.Int32
	_, err := loadWithRetry(t.Context(), cfg, zap.NewNop(), "test",
		func(context.Context) (KeyMaterialProvider, error) {
			calls.Add(1)
			return nil, markTransient(errors.New("server unavailable"))
		})
	require.EqualError(t, err, "server unavailable")
	assert.Greater(t, calls.Load(), int32(1))
}

func TestLoadWithRetryStopsWhenContextIsCancelled(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.InitialInterval = time.Minute
	cfg.MaxInterval = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	var calls atomic.Int32
	_, err := loadWithRetry(ctx, cfg, zap.NewNop(), "test",
		func(context.Context) (KeyMaterialProvider, error) {
			if calls.Add(1) == 1 {
				cancel()
			}
			return nil, markTransient(errors.New("server unavailable"))
		})
	require.ErrorIs(t, err, context.Canceled)
	assert.EqualValues(t, 1, calls.Load())
}

func TestMarkTransient(t *testing.T) {
	assert.NoError(t, markTransient(nil))
	base := errors.New("boom")
	err := markTransient(fmt.Errorf("wrapped: %w", base))
	assert.True(t, isTransient(err))
	assert.ErrorIs(t, err, base)
	assert.False(t, isTransient(base))
}

func TestIsTransientBaoError(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		transient bool
	}{
		{"service unavailable", &openbao.ResponseError{StatusCode: http.StatusServiceUnavailable}, true},
		{"too many requests", &openbao.ResponseError{StatusCode: http.StatusTooManyRequests}, true},
		{"internal error", &openbao.ResponseError{StatusCode: http.StatusInternalServerError}, true},
		{"bad gateway", &openbao.ResponseError{StatusCode: http.StatusBadGateway}, true},
		{"gateway timeout", &openbao.ResponseError{StatusCode: http.StatusGatewayTimeout}, true},
		{"replication lag", &openbao.ResponseError{StatusCode: http.StatusPreconditionFailed}, true},
		{"forbidden", &openbao.ResponseError{StatusCode: http.StatusForbidden}, false},
		{"unauthorized", &openbao.ResponseError{StatusCode: http.StatusUnauthorized}, false},
		{"not found", &openbao.ResponseError{StatusCode: http.StatusNotFound}, false},
		{"secret not found", openbao.ErrSecretNotFound, false},
		{"canceled", context.Canceled, false},
		{"other", errors.New("something else"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.transient, isTransientBaoError(fmt.Errorf("read failed: %w", tt.err)))
		})
	}
}

func TestIsTransientK8sError(t *testing.T) {
	gr := schema.GroupResource{Resource: "secrets"}
	tests := []struct {
		name      string
		err       error
		transient bool
	}{
		{"not found", apierrors.NewNotFound(gr, "s"), true},
		{"timeout", apierrors.NewTimeoutError("timeout", 1), true},
		{"server timeout", apierrors.NewServerTimeout(gr, "get", 1), true},
		{"too many requests", apierrors.NewTooManyRequests("slow down", 1), true},
		{"service unavailable", apierrors.NewServiceUnavailable("down"), true},
		{"internal error", apierrors.NewInternalError(errors.New("boom")), true},
		{"forbidden", apierrors.NewForbidden(gr, "s", errors.New("denied")), false},
		{"unauthorized", apierrors.NewUnauthorized("no token"), false},
		{"canceled", context.Canceled, false},
		{"other", errors.New("something else"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.transient, isTransientK8sError(tt.err))
		})
	}
}

func baoRetryConfig(address string, retry configretry.BackOffConfig) *Config {
	return &Config{
		KeySource: KeySourceConfig{
			Type: keySourceBao,
			Bao: &BaoKeyConfig{
				Address:      address,
				SecretPath:   "verify",
				SecretConfig: SecretConfig{HMACKey: "hmac_key"},
			},
			RetryOnFailure: retry,
		},
	}
}

func newFlakyBaoServer(t *testing.T, failures int32, failStatus int, body []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if requests.Add(1) <= failures {
			w.WriteHeader(failStatus)
			_, _ = w.Write([]byte(`{"errors":["server error"]}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func TestBaoRetriesUnavailableServer(t *testing.T) {
	raw := []byte("bao-hmac-secret")
	srv, requests := newFlakyBaoServer(t, 2, http.StatusServiceUnavailable, baoResponse(t, map[string]any{
		"hmac_key": base64.StdEncoding.EncodeToString(raw),
	}))

	prov, err := newKeyMaterialProvider(t.Context(), baoRetryConfig(srv.URL, fastRetryConfig()), zap.NewNop())
	require.NoError(t, err)
	assert.Equal(t, raw, prov.GetHMACKey())
	assert.EqualValues(t, 3, requests.Load())
}

func TestBaoDoesNotRetryPermissionDenied(t *testing.T) {
	srv, requests := newFlakyBaoServer(t, 100, http.StatusForbidden, nil)

	_, err := newKeyMaterialProvider(t.Context(), baoRetryConfig(srv.URL, fastRetryConfig()), zap.NewNop())
	require.Error(t, err)
	assert.EqualValues(t, 1, requests.Load())
}

func TestBaoDoesNotRetryMissingSecret(t *testing.T) {
	srv, requests := newFlakyBaoServer(t, 100, http.StatusNotFound, nil)

	_, err := newKeyMaterialProvider(t.Context(), baoRetryConfig(srv.URL, fastRetryConfig()), zap.NewNop())
	require.Error(t, err)
	assert.EqualValues(t, 1, requests.Load())
}

func TestBaoRetryDisabledFailsOnFirstError(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.Enabled = false
	srv, requests := newFlakyBaoServer(t, 100, http.StatusServiceUnavailable, nil)

	_, err := newKeyMaterialProvider(t.Context(), baoRetryConfig(srv.URL, cfg), zap.NewNop())
	require.Error(t, err)
	assert.EqualValues(t, 1, requests.Load())
}

func TestBaoGivesUpAfterMaxElapsedTime(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.MaxElapsedTime = 50 * time.Millisecond
	srv, requests := newFlakyBaoServer(t, 1000, http.StatusServiceUnavailable, nil)

	_, err := newKeyMaterialProvider(t.Context(), baoRetryConfig(srv.URL, cfg), zap.NewNop())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read KV v2 secret")
	assert.Greater(t, requests.Load(), int32(1))
}

func TestBaoRetriesConnectionRefused(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.MaxElapsedTime = 50 * time.Millisecond
	start := time.Now()

	_, err := newKeyMaterialProvider(t.Context(), baoRetryConfig("http://127.0.0.1:1", cfg), zap.NewNop())
	require.Error(t, err)
	assert.GreaterOrEqual(t, time.Since(start), cfg.MaxElapsedTime/2)
}

func newK8sFakeClientWithReactor(failures int32, failure error, secret ...runtime.Object) (*fake.Clientset, *atomic.Int32) {
	client := fake.NewSimpleClientset(secret...)
	var gets atomic.Int32
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		if gets.Add(1) <= failures {
			return true, nil, failure
		}
		return false, nil, nil
	})
	return client, &gets
}

func TestK8sSecretRetriesUntilSecretExists(t *testing.T) {
	rawKey := []byte("supersecrethmackey32byteslong!!!!")
	notFound := apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "verify-secret")
	client, gets := newK8sFakeClientWithReactor(2, notFound, makeSecret("verify-secret", "default", map[string][]byte{
		"hmac.key": rawKey,
	}))
	k8sCfg := &K8sSecretConfig{
		Name:         "verify-secret",
		Namespace:    "default",
		SecretConfig: SecretConfig{HMACKey: "hmac.key"},
	}

	prov, err := loadWithRetry(t.Context(), fastRetryConfig(), zap.NewNop(), keySourceK8sSecret,
		func(ctx context.Context) (KeyMaterialProvider, error) {
			return newK8sKeyMaterialProviderWithClient(ctx, client, k8sCfg, zap.NewNop())
		})
	require.NoError(t, err)
	assert.Equal(t, rawKey, prov.GetHMACKey())
	assert.EqualValues(t, 3, gets.Load())
}

func TestK8sSecretRetriesUnavailableAPIServer(t *testing.T) {
	rawKey := []byte("supersecrethmackey32byteslong!!!!")
	client, gets := newK8sFakeClientWithReactor(1, apierrors.NewServiceUnavailable("api server down"),
		makeSecret("verify-secret", "default", map[string][]byte{"hmac.key": rawKey}))
	k8sCfg := &K8sSecretConfig{
		Name:         "verify-secret",
		Namespace:    "default",
		SecretConfig: SecretConfig{HMACKey: "hmac.key"},
	}

	prov, err := loadWithRetry(t.Context(), fastRetryConfig(), zap.NewNop(), keySourceK8sSecret,
		func(ctx context.Context) (KeyMaterialProvider, error) {
			return newK8sKeyMaterialProviderWithClient(ctx, client, k8sCfg, zap.NewNop())
		})
	require.NoError(t, err)
	assert.Equal(t, rawKey, prov.GetHMACKey())
	assert.EqualValues(t, 2, gets.Load())
}

func TestK8sSecretDoesNotRetryForbidden(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "verify-secret", errors.New("denied"))
	client, gets := newK8sFakeClientWithReactor(1000, forbidden)
	k8sCfg := &K8sSecretConfig{
		Name:         "verify-secret",
		Namespace:    "default",
		SecretConfig: SecretConfig{HMACKey: "hmac.key"},
	}

	_, err := loadWithRetry(t.Context(), fastRetryConfig(), zap.NewNop(), keySourceK8sSecret,
		func(ctx context.Context) (KeyMaterialProvider, error) {
			return newK8sKeyMaterialProviderWithClient(ctx, client, k8sCfg, zap.NewNop())
		})
	require.Error(t, err)
	assert.True(t, apierrors.IsForbidden(err))
	assert.EqualValues(t, 1, gets.Load())
}

func TestK8sSecretGivesUpWhenSecretNeverAppears(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.MaxElapsedTime = 50 * time.Millisecond
	client := fake.NewSimpleClientset()
	k8sCfg := &K8sSecretConfig{
		Name:         "verify-secret",
		Namespace:    "default",
		SecretConfig: SecretConfig{HMACKey: "hmac.key"},
	}

	_, err := loadWithRetry(t.Context(), cfg, zap.NewNop(), keySourceK8sSecret,
		func(ctx context.Context) (KeyMaterialProvider, error) {
			return newK8sKeyMaterialProviderWithClient(ctx, client, k8sCfg, zap.NewNop())
		})
	require.Error(t, err)
	assert.True(t, apierrors.IsNotFound(err))
}

func TestK8sSecretNotFoundLogsActionableWarning(t *testing.T) {
	cfg := fastRetryConfig()
	cfg.MaxElapsedTime = 50 * time.Millisecond
	client := fake.NewSimpleClientset()
	k8sCfg := &K8sSecretConfig{
		Name:         "verify-secret",
		Namespace:    "default",
		SecretConfig: SecretConfig{HMACKey: "hmac.key"},
	}
	core, logs := observer.New(zapcore.WarnLevel)
	logger := zap.New(core)

	_, err := loadWithRetry(t.Context(), cfg, logger, keySourceK8sSecret,
		func(ctx context.Context) (KeyMaterialProvider, error) {
			return newK8sKeyMaterialProviderWithClient(ctx, client, k8sCfg, logger)
		})
	require.Error(t, err)

	notFound := logs.FilterMessageSnippet("Secret not found").All()
	require.NotEmpty(t, notFound)
	fields := notFound[0].ContextMap()
	assert.Equal(t, "default/verify-secret", fields["secret"])
	assert.Equal(t, "default", fields["namespace"])
	assert.Equal(t, "verify-secret", fields["name"])
	assert.NotEmpty(t, logs.FilterMessage("Key source unavailable, retrying").All())

	gaveUp := logs.FilterMessage("Key source still unavailable, giving up").All()
	require.Len(t, gaveUp, 1)
	assert.Equal(t, zapcore.ErrorLevel, gaveUp[0].Level)
	assert.Equal(t, keySourceK8sSecret, gaveUp[0].ContextMap()["source"])
}

func TestLoadWithRetryDoesNotLogGiveUpOnPermanentError(t *testing.T) {
	core, logs := observer.New(zapcore.WarnLevel)
	_, err := loadWithRetry(t.Context(), fastRetryConfig(), zap.New(core), "test",
		func(context.Context) (KeyMaterialProvider, error) {
			return nil, errors.New("permission denied")
		})
	require.Error(t, err)
	assert.Zero(t, logs.Len())
}

func TestDefaultRetryOnFailure(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	assert.Equal(t, configretry.NewDefaultBackOffConfig(), cfg.KeySource.RetryOnFailure)
}

func TestRetryOnFailureFromYAML(t *testing.T) {
	cm, err := confmaptest.LoadConf(filepath.Join("testdata", "config.yaml"))
	require.NoError(t, err)

	sub, err := cm.Sub("verify/bao_retry")
	require.NoError(t, err)
	cfg := createDefaultConfig().(*Config)
	require.NoError(t, sub.Unmarshal(cfg))
	require.NoError(t, cfg.Validate())
	retry := cfg.KeySource.RetryOnFailure
	assert.True(t, retry.Enabled)
	assert.Equal(t, time.Second, retry.InitialInterval)
	assert.Equal(t, 10*time.Second, retry.MaxInterval)
	assert.Equal(t, 2*time.Minute, retry.MaxElapsedTime)
	assert.InDelta(t, 2.0, retry.Multiplier, 0)
	assert.InDelta(t, 0.2, retry.RandomizationFactor, 0)

	sub, err = cm.Sub("verify/bao_no_retry")
	require.NoError(t, err)
	cfg = createDefaultConfig().(*Config)
	require.NoError(t, sub.Unmarshal(cfg))
	require.NoError(t, cfg.Validate())
	assert.False(t, cfg.KeySource.RetryOnFailure.Enabled)

	sub, err = cm.Sub("verify/bao")
	require.NoError(t, err)
	cfg = createDefaultConfig().(*Config)
	require.NoError(t, sub.Unmarshal(cfg))
	assert.Equal(t, configretry.NewDefaultBackOffConfig(), cfg.KeySource.RetryOnFailure)
}
