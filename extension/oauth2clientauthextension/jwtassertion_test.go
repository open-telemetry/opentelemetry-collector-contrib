// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oauth2clientauthextension

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"golang.org/x/oauth2"
)

// newTokenResponseServer returns a token endpoint that always answers with
// the given status, content type and body.
func newTokenResponseServer(t *testing.T, status int, contentType, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestPostTokenRequestParsesResponse(t *testing.T) {
	for name, tc := range map[string]struct {
		contentType string
		body        string
	}{
		"json": {
			contentType: "application/json",
			body:        `{"access_token":"tok","token_type":"Bearer","expires_in":3600}`,
		},
		"json string expires_in": {
			contentType: "application/json",
			body:        `{"access_token":"tok","token_type":"Bearer","expires_in":"3600"}`,
		},
		"form encoded": {
			contentType: "application/x-www-form-urlencoded",
			body:        "access_token=tok&token_type=Bearer&expires_in=3600",
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newTokenResponseServer(t, http.StatusOK, tc.contentType, tc.body)

			tok, err := postTokenRequest(t.Context(), srv.URL, "", nil, url.Values{"assertion": {"a"}}, nil)
			require.NoError(t, err)
			assert.Equal(t, "tok", tok.AccessToken)
			assert.Equal(t, "Bearer", tok.TokenType)
			assert.WithinDuration(t, time.Now().Add(time.Hour), tok.Expiry, time.Minute)
		})
	}
}

func TestPostTokenRequestErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		status       int
		body         string
		wantCode     string
		wantContains string
	}{
		"missing access_token": {
			status:       http.StatusOK,
			body:         `{"token_type":"Bearer","expires_in":3600}`,
			wantContains: "missing access_token",
		},
		"empty access_token": {
			status:       http.StatusOK,
			body:         `{"access_token":"","token_type":"Bearer"}`,
			wantContains: "missing access_token",
		},
		"rfc6749 error response": {
			status:   http.StatusUnauthorized,
			body:     `{"error":"invalid_client","error_description":"bad assertion"}`,
			wantCode: "invalid_client",
		},
		"error in 200 response": {
			status:   http.StatusOK,
			body:     `{"error":"invalid_grant"}`,
			wantCode: "invalid_grant",
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newTokenResponseServer(t, tc.status, "application/json", tc.body)

			tok, err := postTokenRequest(t.Context(), srv.URL, "", nil, url.Values{"assertion": {"a"}}, nil)
			require.Error(t, err)
			assert.Nil(t, tok)
			if tc.wantContains != "" {
				assert.ErrorContains(t, err, tc.wantContains)
			}
			if tc.wantCode != "" {
				var retrieveErr *oauth2.RetrieveError
				require.ErrorAs(t, err, &retrieveErr)
				assert.Equal(t, tc.wantCode, retrieveErr.ErrorCode)
			}
		})
	}
}

func TestPostTokenRequestEndpointParams(t *testing.T) {
	srv := newTokenResponseServer(t, http.StatusOK, "application/json", `{"access_token":"tok"}`)

	for name, tc := range map[string]struct {
		clientID       string
		endpointParams url.Values
		wantErr        string
	}{
		"extension param": {
			endpointParams: url.Values{"assertion": {"other"}},
			wantErr:        `cannot overwrite parameter "assertion"`,
		},
		"client_id": {
			clientID:       "my-client",
			endpointParams: url.Values{"client_id": {"other"}},
			wantErr:        `cannot overwrite parameter "client_id"`,
		},
		"grant_type": {
			endpointParams: url.Values{"grant_type": {"custom"}},
		},
		"new param": {
			endpointParams: url.Values{"audience": {"api"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := postTokenRequest(t.Context(), srv.URL, tc.clientID, nil, url.Values{"assertion": {"a"}}, tc.endpointParams)
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			assert.NoError(t, err)
		})
	}
}

// TestJWTBearerTokenRequestForm checks the exact form the jwt-bearer grant
// sends: no client_id, no client secret and no Authorization header.
func TestJWTBearerTokenRequestForm(t *testing.T) {
	srv, requests := newFakeTokenServer(t)

	authenticator, err := newClientAuthenticator(&Config{
		ClientID:                 "my-client",
		ClientCertificateKeyFile: "testdata/client.key",
		GrantType:                grantTypeJWTBearer,
		Scopes:                   []string{"A", "B"},
		TokenURL:                 srv.URL,
		EndpointParams:           url.Values{"audience": {"api"}},
	}, zap.NewNop())
	require.NoError(t, err)

	tok, err := authenticator.Token(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "access-token", tok.AccessToken)

	reqs := requests()
	require.Len(t, reqs, 1)
	assert.Empty(t, reqs[0].authHeader)
	form := reqs[0].form
	assert.NotEmpty(t, form.Get("assertion"))
	form.Del("assertion")
	assert.Equal(t, url.Values{
		"grant_type": {grantTypeJWTBearer},
		"scope":      {"A B"},
		"audience":   {"api"},
	}, form)
}
