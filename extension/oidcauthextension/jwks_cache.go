// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oidcauthextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/oidcauthextension"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
)

const jwksCacheTTL = 5 * time.Minute

// expiringRemoteKeySet verifies tokens against a remote JWKS URL, caching keys
// for a fixed TTL. The lock never covers network I/O or signature
// verification, and refresh results are published before waiters are woken, so
// a failed refresh cannot stick to the next request and rotated-out keys stop
// authenticating immediately.
type expiringRemoteKeySet struct {
	client *http.Client
	url    string
	now    func() time.Time

	mu         sync.Mutex
	keys       []jose.JSONWebKey
	expiresAt  time.Time
	generation uint64 // bumped on every successful refresh
	inflight   *keyRefresh
}

// keyRefresh lets concurrent requests share one in-flight fetch.
type keyRefresh struct {
	done chan struct{}
	keys []jose.JSONWebKey
	err  error
}

func newExpiringRemoteKeySet(client *http.Client, url string) *expiringRemoteKeySet {
	return &expiringRemoteKeySet{client: client, url: url, now: time.Now}
}

func (s *expiringRemoteKeySet) VerifySignature(ctx context.Context, token string) ([]byte, error) {
	// The verifier has already rejected unsupported algorithms.
	jws, err := jose.ParseSignedCompact(token, allSupportedAlgorithms)
	if err != nil {
		return nil, fmt.Errorf("oidc: malformed jwt: %w", err)
	}
	keyID := ""
	if len(jws.Signatures) > 0 {
		keyID = jws.Signatures[0].Header.KeyID
	}

	// verifiedGen is the cache generation that already failed to verify this
	// token, so a kid miss triggers one refresh rather than one per request.
	var verifiedGen uint64
	for {
		s.mu.Lock()
		if s.now().Before(s.expiresAt) && s.generation != verifiedGen {
			// Snapshot the cache and verify outside the lock.
			gen, keys := s.generation, s.keys
			s.mu.Unlock()
			if payload, ok := verifyWithKeys(jws, keys, keyID); ok {
				return payload, nil
			}
			// Unknown key ID: the provider may have rotated keys, refetch once.
			verifiedGen = gen
			continue
		}
		if s.inflight == nil {
			s.inflight = &keyRefresh{done: make(chan struct{})}
			// Detached from any caller's context so one caller's cancellation
			// cannot fail the others; bounded by the HTTP client's timeout.
			go s.refresh(context.WithoutCancel(ctx), s.inflight)
		}
		inflight := s.inflight
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-inflight.done:
			return inflight.verify(jws, keyID)
		}
	}
}

// refresh fetches the key set, then publishes the refreshed cache and the
// result before waking waiters. An expired cache is never a fallback when the
// fetch fails.
func (s *expiringRemoteKeySet) refresh(ctx context.Context, r *keyRefresh) {
	keys, err := s.fetchKeys(ctx)
	s.mu.Lock()
	if err == nil {
		s.keys = keys
		s.expiresAt = s.now().Add(jwksCacheTTL)
		s.generation++
	}
	s.inflight = nil
	s.mu.Unlock()
	r.keys = keys
	r.err = err
	close(r.done)
}

func (r *keyRefresh) verify(jws *jose.JSONWebSignature, keyID string) ([]byte, error) {
	if r.err != nil {
		return nil, fmt.Errorf("fetching keys %w", r.err)
	}
	if payload, ok := verifyWithKeys(jws, r.keys, keyID); ok {
		return payload, nil
	}
	return nil, errors.New("failed to verify id token signature")
}

func verifyWithKeys(jws *jose.JSONWebSignature, keys []jose.JSONWebKey, keyID string) ([]byte, bool) {
	for i := range keys {
		if keyID == "" || keys[i].KeyID == keyID {
			if payload, err := jws.Verify(&keys[i]); err == nil {
				return payload, true
			}
		}
	}
	return nil, false
}

// fetchKeys retrieves the key set from the remote URL.
func (s *expiringRemoteKeySet) fetchKeys(ctx context.Context) ([]jose.JSONWebKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("oidc: can't create request: %w", err)
	}
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc: get keys failed %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("unable to read response body: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("oidc: get keys failed: %s %s", resp.Status, body)
	}

	var keySet jwkJSON
	if err := unmarshalKeys(resp, body, &keySet); err != nil {
		return nil, fmt.Errorf("oidc: failed to decode keys: %w %s", err, body)
	}
	return keySet.Keys, nil
}

func unmarshalKeys(r *http.Response, body []byte, v any) error {
	err := json.Unmarshal(body, v)
	if err == nil {
		return nil
	}
	ct := r.Header.Get("Content-Type")
	mediaType, _, parseErr := mime.ParseMediaType(ct)
	if parseErr == nil && mediaType == "application/json" {
		return fmt.Errorf("got Content-Type = application/json, but could not unmarshal as JSON: %w", err)
	}
	return fmt.Errorf("expected Content-Type = application/json, got %q: %w", ct, err)
}

// jwkJSON unmarshals a JSON Web Key Set, skipping keys with unsupported
// algorithms or key types instead of failing the whole set.
type jwkJSON struct {
	Keys []jose.JSONWebKey
}

func (j *jwkJSON) UnmarshalJSON(data []byte) error {
	var raw struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, key := range raw.Keys {
		var metadata struct {
			Alg string `json:"alg"`
		}
		if err := json.Unmarshal(key, &metadata); err != nil {
			return err
		}
		if metadata.Alg != "" {
			// https://datatracker.ietf.org/doc/html/rfc7517#section-4.4
			if !slices.Contains(allSupportedAlgorithms, jose.SignatureAlgorithm(metadata.Alg)) {
				continue
			}
		}
		var jwk jose.JSONWebKey
		if err := json.Unmarshal(key, &jwk); err != nil {
			// https://datatracker.ietf.org/doc/html/rfc7517#section-5
			if errors.Is(err, jose.ErrUnsupportedKeyType) {
				continue
			}
			return err
		}
		j.Keys = append(j.Keys, jwk)
	}
	return nil
}
