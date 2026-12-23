// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oidcauthextension

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func cacheTestVerifier(t *testing.T, url string, now func() time.Time) *oidc.IDTokenVerifier {
	t.Helper()
	keys := newExpiringRemoteKeySet(http.DefaultClient, url)
	keys.now = now
	return oidc.NewVerifier(url, keys, &oidc.Config{ClientID: "collector", Now: now})
}

func TestJWKSCacheExpiresDespiteContinuedUse(t *testing.T) {
	t.Parallel()
	keyA, err := createPrivateKey()
	require.NoError(t, err)
	keyB, err := createPrivateKey()
	require.NoError(t, err)
	var body atomic.Value
	body.Store(jwksResponse(t, keyA, "a"))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(body.Load().([]byte))
	}))
	t.Cleanup(server.Close)
	now := time.Now()
	verifier := cacheTestVerifier(t, server.URL, func() time.Time { return now })
	claims := jwksClaims(server.URL)
	claims["exp"] = now.Add(time.Hour).Unix()
	tokenA := jwksToken(t, keyA, "a", claims)
	_, err = verifier.Verify(t.Context(), tokenA)
	require.NoError(t, err)
	body.Store(jwksResponse(t, keyB, "b"))
	// Keep presenting the same unexpired token. No new kid arrives to trigger
	// go-oidc's normal rotation handling, and cache hits must not extend the TTL.
	for range 4 {
		now = now.Add(time.Minute)
		_, err = verifier.Verify(t.Context(), tokenA)
		require.NoError(t, err)
	}
	assert.EqualValues(t, 1, requests.Load())
	now = now.Add(time.Minute)
	_, err = verifier.Verify(t.Context(), tokenA)
	require.Error(t, err, "a removed key must stop authenticating after five minutes")
	assert.EqualValues(t, 2, requests.Load())
	tokenB := jwksToken(t, keyB, "b", claims)
	_, err = verifier.Verify(t.Context(), tokenB)
	require.NoError(t, err, "the refreshed key must authenticate without a restart")
}

func TestJWKSCacheExpiredRefreshFailsClosed(t *testing.T) {
	t.Parallel()
	key, err := createPrivateKey()
	require.NoError(t, err)
	good := jwksResponse(t, key, "key")
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unavailable", http.StatusServiceUnavailable, "unavailable"},
		{"malformed", http.StatusOK, "not JSON"},
		{"empty keys", http.StatusOK, `{"keys":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failed atomic.Bool
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if failed.Load() {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				_, _ = w.Write(good)
			}))
			t.Cleanup(server.Close)
			now := time.Now()
			verifier := cacheTestVerifier(t, server.URL, func() time.Time { return now })
			claims := jwksClaims(server.URL)
			claims["exp"] = now.Add(time.Hour).Unix()
			token := jwksToken(t, key, "key", claims)
			_, err := verifier.Verify(t.Context(), token)
			require.NoError(t, err)
			failed.Store(true)
			now = now.Add(jwksCacheTTL)
			_, err = verifier.Verify(t.Context(), token)
			require.Error(t, err, "expired cached keys must not be a fallback when refresh fails")
			assert.EqualValues(t, 2, requests.Load())
			failed.Store(false)
			_, err = verifier.Verify(t.Context(), token)
			require.NoError(t, err, "authentication must recover when the endpoint recovers")
		})
	}
}

func TestJWKSCacheConcurrentExpiry(t *testing.T) {
	t.Parallel()
	key, err := createPrivateKey()
	require.NoError(t, err)
	body := jwksResponse(t, key, "key")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	now := time.Now()
	verifier := cacheTestVerifier(t, server.URL, func() time.Time { return now })
	claims := jwksClaims(server.URL)
	claims["exp"] = now.Add(time.Hour).Unix()
	token := jwksToken(t, key, "key", claims)
	_, err = verifier.Verify(t.Context(), token)
	require.NoError(t, err)
	now = now.Add(jwksCacheTTL)
	errors := make(chan error, 16)
	for range cap(errors) {
		go func() {
			_, err := verifier.Verify(t.Context(), token)
			errors <- err
		}()
	}
	for range cap(errors) {
		require.NoError(t, <-errors)
	}
	assert.EqualValues(t, 2, requests.Load(), "concurrent requests share a single refresh")
}

func TestJWKSSetSkipsUnsupportedKeys(t *testing.T) {
	t.Parallel()
	key, err := createPrivateKey()
	require.NoError(t, err)
	var good struct {
		Keys []json.RawMessage `json:"keys"`
	}
	require.NoError(t, json.Unmarshal(jwksResponse(t, key, "key"), &good))
	mixed, err := json.Marshal(map[string]any{"keys": []any{
		json.RawMessage(`{"kty":"EC","alg":"ES256K"}`), // unsupported alg
		json.RawMessage(`{"kty":"AKP"}`),               // unsupported kty
		good.Keys[0],
	}})
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		body []byte
		err  string
	}{
		{"unsupported keys are skipped", mixed, ""},
		{"malformed supported key fails", []byte(`{"keys":[{"kty":"RSA","alg":"RS256","n":"!invalid!","e":"AQAB"}]}`), "failed to decode keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tc.body) }))
			t.Cleanup(server.Close)
			now := time.Now()
			verifier := cacheTestVerifier(t, server.URL, func() time.Time { return now })
			claims := jwksClaims(server.URL)
			claims["exp"] = now.Add(time.Hour).Unix()
			token := jwksToken(t, key, "key", claims)
			_, err := verifier.Verify(t.Context(), token)
			if tc.err == "" {
				require.NoError(t, err, "the valid key in a mixed set remains usable")
			} else {
				require.ErrorContains(t, err, tc.err)
			}
		})
	}
}

func TestUnmarshalKeysErrorMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		contentType string
		want        string
	}{
		{"json content type", "application/json", "could not unmarshal as JSON"},
		{"wrong content type", "text/plain; charset=utf-8", `expected Content-Type = application/json, got "text/plain; charset=utf-8"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{"Content-Type": {tc.contentType}}}
			err := unmarshalKeys(resp, []byte("not JSON"), &jwkJSON{})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestJWKSCacheRefreshSurvivesCallerCancellation(t *testing.T) {
	t.Parallel()
	key, err := createPrivateKey()
	require.NoError(t, err)
	body := jwksResponse(t, key, "key")
	respond := make(chan struct{})
	var release sync.Once
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		<-respond
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { release.Do(func() { close(respond) }) })
	now := time.Now()
	verifier := cacheTestVerifier(t, server.URL, func() time.Time { return now })
	claims := jwksClaims(server.URL)
	claims["exp"] = now.Add(time.Hour).Unix()
	token := jwksToken(t, key, "key", claims)

	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		_, err := verifier.Verify(ctx, token)
		errCh <- err
	}()
	require.Eventually(t, func() bool { return requests.Load() == 1 }, time.Minute, time.Millisecond)

	// The second caller shares the canceled caller's in-flight refresh.
	verified := make(chan error, 1)
	go func() {
		_, err := verifier.Verify(t.Context(), token)
		verified <- err
	}()
	cancel()
	// The verifier wraps key set errors with %v, so the chain breaks here.
	require.ErrorContains(t, <-errCh, context.Canceled.Error())
	release.Do(func() { close(respond) })
	require.NoError(t, <-verified, "the shared refresh must outlive the canceled caller")
	assert.EqualValues(t, 1, requests.Load())
}
