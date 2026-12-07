// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oauth2clientauthextension

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostTokenRequestMissingAccessToken(t *testing.T) {
	for name, body := range map[string]string{
		"absent": `{"token_type":"Bearer","expires_in":3600}`,
		"empty":  `{"access_token":"","token_type":"Bearer","expires_in":3600}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			tok, err := postTokenRequest(t.Context(), srv.URL, url.Values{"grant_type": {"client_credentials"}}, nil)
			require.ErrorIs(t, err, errMissingAccessToken)
			assert.Nil(t, tok)
		})
	}
}
