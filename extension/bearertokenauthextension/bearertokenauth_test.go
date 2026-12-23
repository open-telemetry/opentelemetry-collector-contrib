// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package bearertokenauthextension

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.uber.org/zap/zaptest"
	"golang.org/x/oauth2"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/internal/credentialsfile"
)

// contextTokenSource mirrors the unexported interface that the Kafka exporter
// and receiver type-assert an `oauthbearer_token_source` extension to, so that
// the signature cannot drift without this package failing to build.
type contextTokenSource interface {
	Token(context.Context) (*oauth2.Token, error)
}

var _ contextTokenSource = (*bearerTokenAuth)(nil)

func TestPerRPCAuth(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.BearerToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."

	// test meta data is properly
	bauth := newBearerTokenAuth(cfg, nil)
	assert.NotNil(t, bauth)
	perRPCAuth := &perRPCAuth{auth: bauth}
	md, err := perRPCAuth.GetRequestMetadata(t.Context())
	assert.NoError(t, err)
	expectedMetadata := map[string]string{
		"authorization": "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...",
	}
	assert.Equal(t, expectedMetadata, md)

	// always true
	ok := perRPCAuth.RequireTransportSecurity()
	assert.True(t, ok)
}

type mockRoundTripper struct{}

func (*mockRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp := &http.Response{StatusCode: http.StatusOK, Header: map[string][]string{}}
	for k, v := range req.Header {
		resp.Header.Set(k, v[0])
	}
	return resp, nil
}

func TestBearerAuthenticatorHttp(t *testing.T) {
	scheme := "TestScheme"
	cfg := createDefaultConfig().(*Config)
	cfg.BearerToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."
	cfg.Scheme = scheme

	bauth := newBearerTokenAuth(cfg, nil)
	assert.NotNil(t, bauth)

	base := &mockRoundTripper{}
	c, err := bauth.RoundTripper(base)
	assert.NoError(t, err)
	assert.NotNil(t, c)

	request := &http.Request{Method: http.MethodGet}
	resp, err := c.RoundTrip(request)
	assert.NoError(t, err)
	authHeaderValue := resp.Header.Get("Authorization")
	assert.Equal(t, authHeaderValue, fmt.Sprintf("%s %s", scheme, string(cfg.BearerToken)))
}

func TestBearerAuthenticator(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.BearerToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."

	bauth := newBearerTokenAuth(cfg, nil)
	assert.NotNil(t, bauth)

	assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
	credential, err := bauth.PerRPCCredentials()

	assert.NoError(t, err)
	assert.NotNil(t, credential)

	md, err := credential.GetRequestMetadata(t.Context())
	expectedMd := map[string]string{
		"authorization": fmt.Sprintf("Bearer %s", string(cfg.BearerToken)),
	}
	assert.Equal(t, expectedMd, md)
	assert.NoError(t, err)
	assert.True(t, credential.RequireTransportSecurity())

	roundTripper, _ := bauth.RoundTripper(&mockRoundTripper{})
	orgHeaders := http.Header{
		"Foo": {"bar"},
	}
	expectedHeaders := http.Header{
		"Foo":           {"bar"},
		"Authorization": {"Bearer " + string(cfg.BearerToken)},
	}

	resp, err := roundTripper.RoundTrip(&http.Request{Header: orgHeaders})
	assert.NoError(t, err)
	assert.Equal(t, expectedHeaders, resp.Header)
	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerStartWatchStop(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Filename = filepath.Join("testdata", t.Name()+".token")

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	assert.NotNil(t, bauth)

	assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
	// Start is idempotent: a repeat call is a no-op.
	assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))

	credential, err := bauth.PerRPCCredentials()
	assert.NoError(t, err)
	assert.NotNil(t, credential)

	token, err := os.ReadFile(cfg.Filename)
	assert.NoError(t, err)

	tokenStr := fmt.Sprintf("Bearer %s", token)
	expectedMd := map[string]string{
		"authorization": tokenStr,
	}

	// Start loads the token asynchronously, so wait until it is available.
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		md, mdErr := credential.GetRequestMetadata(t.Context())
		assert.NoError(c, mdErr)
		assert.Equal(c, expectedMd, md)
	}, 5*time.Second, 50*time.Millisecond)
	assert.True(t, credential.RequireTransportSecurity())

	// change file content once
	assert.NoError(t, os.WriteFile(cfg.Filename, fmt.Appendf(nil, "%stest", token), 0o600))
	credential, _ = bauth.PerRPCCredentials()
	expectedMd["authorization"] = tokenStr + "test"
	// The watcher reloads the token asynchronously, so poll until it is applied.
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		md, mdErr := credential.GetRequestMetadata(t.Context())
		assert.NoError(c, mdErr)
		assert.Equal(c, expectedMd, md)
	}, 5*time.Second, 50*time.Millisecond)

	// change file content back
	assert.NoError(t, os.WriteFile(cfg.Filename, token, 0o600))
	credential, _ = bauth.PerRPCCredentials()
	expectedMd["authorization"] = tokenStr
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		md, mdErr := credential.GetRequestMetadata(t.Context())
		assert.NoError(c, mdErr)
		assert.Equal(c, expectedMd, md)
	}, 5*time.Second, 50*time.Millisecond)

	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerTokenUpdateForGrpc(t *testing.T) {
	// prepare
	cfg := createDefaultConfig().(*Config)
	cfg.BearerToken = "1234"

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	assert.NotNil(t, bauth)

	perRPCAuth, err := bauth.PerRPCCredentials()
	assert.NoError(t, err)

	ctx := t.Context()
	assert.NoError(t, bauth.Start(ctx, componenttest.NewNopHost()))

	// initial token, OK
	md, err := perRPCAuth.GetRequestMetadata(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, map[string]string{"authorization": "Bearer " + "1234"}, md)

	// update the token
	bauth.setAuthorizationValues([]string{"5678"})
	md, err = perRPCAuth.GetRequestMetadata(t.Context())
	assert.NoError(t, err)
	assert.Equal(t, map[string]string{"authorization": "Bearer " + "5678"}, md)

	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerServerAuthenticateWithScheme(t *testing.T) {
	const token = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..." // #nosec
	cfg := createDefaultConfig().(*Config)
	cfg.Scheme = "Bearer"
	cfg.BearerToken = token

	// Validate both HTTP canonical and lowercase gRPC metadata forms for header keys.
	for _, headerKey := range []string{http.CanonicalHeaderKey("authorization"), strings.ToLower("authorization")} {
		t.Run("header="+headerKey, func(t *testing.T) {
			bauth := newBearerTokenAuth(cfg, nil)
			assert.NotNil(t, bauth)

			ctx := t.Context()
			assert.NoError(t, bauth.Start(ctx, componenttest.NewNopHost()))

			_, err := bauth.Authenticate(ctx, map[string][]string{headerKey: {"Bearer " + token}})
			assert.NoError(t, err)

			_, err = bauth.Authenticate(ctx, map[string][]string{headerKey: {"Bearer " + "1234"}})
			assert.Error(t, err)

			_, err = bauth.Authenticate(ctx, map[string][]string{headerKey: {"" + token}})
			assert.Error(t, err)

			assert.NoError(t, bauth.Shutdown(t.Context()))
		})
	}
}

func TestBearerServerAuthenticate(t *testing.T) {
	const token = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..." // #nosec
	cfg := createDefaultConfig().(*Config)
	cfg.Scheme = ""
	cfg.BearerToken = token

	// Validate both HTTP canonical and lowercase gRPC metadata forms for header keys.
	for _, headerKey := range []string{http.CanonicalHeaderKey("authorization"), strings.ToLower("authorization")} {
		t.Run("header="+headerKey, func(t *testing.T) {
			bauth := newBearerTokenAuth(cfg, nil)
			assert.NotNil(t, bauth)

			ctx := t.Context()
			assert.NoError(t, bauth.Start(ctx, componenttest.NewNopHost()))

			_, err := bauth.Authenticate(ctx, map[string][]string{headerKey: {"Bearer " + token}})
			assert.Error(t, err)

			_, err = bauth.Authenticate(ctx, map[string][]string{headerKey: {"Bearer " + "1234"}})
			assert.Error(t, err)

			_, err = bauth.Authenticate(ctx, map[string][]string{headerKey: {"invalidtoken"}})
			assert.Error(t, err)

			_, err = bauth.Authenticate(ctx, map[string][]string{headerKey: {token}})
			assert.NoError(t, err)

			assert.NoError(t, bauth.Shutdown(t.Context()))
		})
	}
}

func TestBearerTokenMultipleTokens(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Scheme = "Bearer"
	cfg.Tokens = []configopaque.String{"token1", "token2"}

	// Validate both HTTP canonical and lowercase gRPC metadata forms for header keys.
	for _, headerKey := range []string{http.CanonicalHeaderKey("authorization"), strings.ToLower("authorization")} {
		t.Run("header="+headerKey, func(t *testing.T) {
			bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
			assert.NotNil(t, bauth)

			assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
			credential, err := bauth.PerRPCCredentials()
			assert.NoError(t, err)
			assert.NotNil(t, credential)

			expectedMd := map[string]string{
				"authorization": "Bearer token1",
			}
			// Start loads the tokens asynchronously, so wait until they are available.
			assert.EventuallyWithT(t, func(c *assert.CollectT) {
				md, mdErr := credential.GetRequestMetadata(t.Context())
				assert.NoError(c, mdErr)
				assert.Equal(c, expectedMd, md)
			}, 5*time.Second, 50*time.Millisecond)
			assert.True(t, credential.RequireTransportSecurity())

			// Test Authenticate with multiple tokens
			headers := map[string][]string{
				headerKey: {"Bearer token1"},
			}
			ctx := t.Context()
			newCtx, err := bauth.Authenticate(ctx, headers)
			assert.NoError(t, err)
			assert.Equal(t, ctx, newCtx)

			headers = map[string][]string{
				headerKey: {"Bearer token2"},
			}
			newCtx, err = bauth.Authenticate(ctx, headers)
			assert.NoError(t, err)
			assert.Equal(t, ctx, newCtx)

			headers = map[string][]string{
				headerKey: {"Bearer invalidtoken"},
			}
			_, err = bauth.Authenticate(ctx, headers)
			assert.Error(t, err)

			assert.NoError(t, bauth.Shutdown(t.Context()))
		})
	}
}

func TestBearerTokenMultipleTokensInFile(t *testing.T) {
	scheme := "Bearer"
	filename := filepath.Join("testdata", t.Name()+".tokens")
	fileContent := "token1\ntoken2"
	err := os.WriteFile(filename, []byte(fileContent), 0o600)
	assert.NoError(t, err)
	defer os.Remove(filename)

	cfg := createDefaultConfig().(*Config)
	cfg.Scheme = scheme
	cfg.Filename = filename

	// Validate both HTTP canonical and lowercase gRPC metadata forms for header keys.
	for _, headerKey := range []string{http.CanonicalHeaderKey("authorization"), strings.ToLower("authorization")} {
		t.Run("header="+headerKey, func(t *testing.T) {
			bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
			assert.NotNil(t, bauth)

			assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
			credential, err := bauth.PerRPCCredentials()
			assert.NoError(t, err)
			assert.NotNil(t, credential)

			expectedMd := map[string]string{
				"authorization": "Bearer token1",
			}
			// Start loads the tokens asynchronously, so wait until they are available.
			assert.EventuallyWithT(t, func(c *assert.CollectT) {
				md, mdErr := credential.GetRequestMetadata(t.Context())
				assert.NoError(c, mdErr)
				assert.Equal(c, expectedMd, md)
			}, 5*time.Second, 50*time.Millisecond)
			assert.True(t, credential.RequireTransportSecurity())

			// Test Authenticate with multiple tokens
			headers := map[string][]string{
				headerKey: {"Bearer token1"},
			}
			ctx := t.Context()
			newCtx, err := bauth.Authenticate(ctx, headers)
			assert.NoError(t, err)
			assert.Equal(t, ctx, newCtx)

			headers = map[string][]string{
				headerKey: {"Bearer token2"},
			}
			newCtx, err = bauth.Authenticate(ctx, headers)
			assert.NoError(t, err)
			assert.Equal(t, ctx, newCtx)

			headers = map[string][]string{
				headerKey: {"Bearer invalidtoken"},
			}
			_, err = bauth.Authenticate(ctx, headers)
			assert.Error(t, err)

			assert.NoError(t, bauth.Shutdown(t.Context()))
		})
	}
}

func TestAuthenticateErrorDoesNotExposeToken(t *testing.T) {
	const validToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..." // #nosec
	const invalidToken = "supersecretinvalidtoken123"

	cfg := createDefaultConfig().(*Config)
	cfg.Scheme = "Bearer"
	cfg.BearerToken = validToken

	bauth := newBearerTokenAuth(cfg, nil)
	assert.NotNil(t, bauth)

	ctx := t.Context()
	assert.NoError(t, bauth.Start(ctx, componenttest.NewNopHost()))

	// Authenticate with an invalid token
	_, err := bauth.Authenticate(ctx, map[string][]string{"authorization": {"Bearer " + invalidToken}})
	assert.Error(t, err)

	// The error message must NOT contain the invalid token value
	assert.NotContains(t, err.Error(), invalidToken,
		"error message should not expose the bearer token value")

	// The error message must NOT contain the valid/expected token either
	assert.NotContains(t, err.Error(), validToken,
		"error message should not expose the expected token value")

	// Verify the error still communicates the authentication failure
	assert.Contains(t, err.Error(), "does not match",
		"error message should indicate authentication failure")

	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestCustomHeaderRoundTrip(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Header = "X-Custom-Authorization"
	cfg.Scheme = ""
	cfg.BearerToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."

	bauth := newBearerTokenAuth(cfg, nil)
	assert.NotNil(t, bauth)

	base := &mockRoundTripper{}
	c, err := bauth.RoundTripper(base)
	assert.NoError(t, err)
	assert.NotNil(t, c)

	request := &http.Request{Method: http.MethodGet}
	resp, err := c.RoundTrip(request)
	assert.NoError(t, err)
	authHeaderValue := resp.Header.Get(cfg.Header)
	assert.Equal(t, authHeaderValue, string(cfg.BearerToken))
}

func TestCustomHeaderGetRequestMetadata(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Header = "X-Custom-Authorization"
	cfg.Scheme = ""
	cfg.BearerToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."

	bauth := newBearerTokenAuth(cfg, nil)
	assert.NotNil(t, bauth)

	assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
	credential, err := bauth.PerRPCCredentials()

	assert.NoError(t, err)
	assert.NotNil(t, credential)

	md, err := credential.GetRequestMetadata(t.Context())
	expectedMd := map[string]string{
		strings.ToLower(cfg.Header): string(cfg.BearerToken),
	}
	assert.Equal(t, expectedMd, md)
	assert.NoError(t, err)
}

func TestCustomHeaderAuthenticate(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Header = "X-Custom-Authorization"
	cfg.Scheme = ""
	cfg.BearerToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."

	// Validate both HTTP canonical and lowercase gRPC metadata forms for header keys.
	for _, headerKey := range []string{http.CanonicalHeaderKey(cfg.Header), strings.ToLower(cfg.Header)} {
		t.Run("header="+headerKey, func(t *testing.T) {
			bauth := newBearerTokenAuth(cfg, nil)
			assert.NotNil(t, bauth)

			ctx := t.Context()
			assert.NoError(t, bauth.Start(ctx, componenttest.NewNopHost()))

			_, err := bauth.Authenticate(ctx, map[string][]string{headerKey: {string(cfg.BearerToken)}})
			assert.NoError(t, err)

			assert.NoError(t, bauth.Shutdown(t.Context()))
		})
	}
}

func TestBearerTokenFileWithComments(t *testing.T) {
	scheme := "Bearer"
	filename := filepath.Join("testdata", t.Name()+".tokens")

	// Create file with various comment styles like:
	// Full comment line (using # token)
	// Standard # comment
	// C-style // comment
	// Plain text note
	// Token with no comment
	fileContent := "# comment line\ntoken1 # primary\ntoken2 // secondary\ntoken3 DO NOT DELETE\ntoken4"
	err := os.WriteFile(filename, []byte(fileContent), 0o600)
	assert.NoError(t, err)
	defer os.Remove(filename)

	cfg := createDefaultConfig().(*Config)
	cfg.Scheme = scheme
	cfg.Filename = filename

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	assert.NotNil(t, bauth)

	assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))

	ctx := t.Context()

	// Verification. Start loads the tokens asynchronously, so wait until they
	// are available before authenticating.
	tokens := []string{"token1", "token2", "token3", "token4"}
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		for _, token := range tokens {
			headers := map[string][]string{"authorization": {"Bearer " + token}}
			_, authErr := bauth.Authenticate(ctx, headers)
			assert.NoError(c, authErr, "Failed to authenticate with token: %s", token)
		}
	}, 5*time.Second, 50*time.Millisecond)

	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerTokenFileEmptiedRevokesTokens(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "tokens")
	require.NoError(t, os.WriteFile(filename, []byte("token1\ntoken2\n"), 0o600))

	cfg := createDefaultConfig().(*Config)
	cfg.Filename = filename

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	require.NotNil(t, bauth)
	require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

	ctx := t.Context()
	tokens := []string{"token1", "token2"}
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		for _, token := range tokens {
			_, authErr := bauth.Authenticate(ctx, map[string][]string{"authorization": {"Bearer " + token}})
			assert.NoError(c, authErr)
		}
	}, 5*time.Second, 50*time.Millisecond)

	// Emptying the token file revokes every token.
	require.NoError(t, os.Truncate(filename, 0))
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		for _, token := range append(tokens, "") {
			_, authErr := bauth.Authenticate(ctx, map[string][]string{"authorization": {"Bearer " + token}})
			assert.Error(c, authErr)
		}
	}, 5*time.Second, 50*time.Millisecond)
}

// The token file format applies to the content of `filename` only: the whole
// inline token is the credential, not its first whitespace-delimited word.
func TestBearerInlineTokenIsNotParsedAsTokenFile(t *testing.T) {
	tests := []struct {
		name     string
		scheme   string
		token    string
		accepted string
		rejected []string
	}{
		{
			name:     "header value as token with empty scheme",
			scheme:   "",
			token:    "Bearer 1234",
			accepted: "Bearer 1234",
			rejected: []string{"Bearer", "Bearer 12", "1234", ""},
		},
		{
			name:     "token with spaces",
			scheme:   "Bearer",
			token:    "correct horse battery",
			accepted: "Bearer correct horse battery",
			rejected: []string{"Bearer correct", "Bearer correct horse", "Bearer"},
		},
		{
			name:     "token starting with a number sign",
			scheme:   "Bearer",
			token:    "#1234 5678",
			accepted: "Bearer #1234 5678",
			rejected: []string{"Bearer #1234", "Bearer", "Bearer "},
		},
		{
			name:     "surrounding whitespace is trimmed",
			scheme:   "Bearer",
			token:    " 1234\n",
			accepted: "Bearer 1234",
			rejected: []string{"Bearer", "Bearer "},
		},
		{
			name:     "blank token with empty scheme",
			scheme:   "",
			token:    " \n",
			rejected: []string{"", " ", " \n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Scheme = tt.scheme
			cfg.BearerToken = configopaque.String(tt.token)

			bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
			require.NotNil(t, bauth)
			require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))

			// The same value is sent as a client and expected as a server.
			assert.Equal(t, tt.accepted, bauth.authorizationValue())
			if tt.accepted != "" {
				_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {tt.accepted}})
				assert.NoError(t, err)
			}
			for _, value := range tt.rejected {
				_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {value}})
				assert.Error(t, err, "authenticated with %q", value)
			}

			assert.NoError(t, bauth.Shutdown(t.Context()))
		})
	}
}

func TestBearerTokenFileWithByteOrderMark(t *testing.T) {
	const bom = "\ufeff"

	tests := []struct {
		name        string
		fileContent string
		valid       []string
		invalid     []string
	}{
		{
			name:        "comment line",
			fileContent: bom + "# comment line\ntoken1\n",
			valid:       []string{"token1"},
			invalid:     []string{bom + "#", "#"},
		},
		{
			name:        "comment line with CRLF",
			fileContent: bom + "# comment line\r\ntoken1\r\n",
			valid:       []string{"token1"},
			invalid:     []string{bom + "#", "#"},
		},
		{
			name:        "empty line",
			fileContent: bom + "\ntoken1\n",
			valid:       []string{"token1"},
			invalid:     []string{bom},
		},
		{
			name:        "indented comment line",
			fileContent: bom + "  # comment line\ntoken1\n",
			valid:       []string{"token1"},
			invalid:     []string{bom, bom + "#"},
		},
		{
			name:        "token",
			fileContent: bom + "token1 # primary\ntoken2\n",
			valid:       []string{"token1", "token2"},
			invalid:     []string{bom + "token1"},
		},
		{
			name:        "comment line after a token",
			fileContent: "token1\n" + bom + "# comment line\n",
			valid:       []string{"token1"},
			invalid:     []string{bom + "#", "#"},
		},
		{
			name:        "byte order mark only",
			fileContent: bom + "\n",
			invalid:     []string{bom},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "tokens")
			require.NoError(t, os.WriteFile(filename, []byte(tt.fileContent), 0o600))

			cfg := createDefaultConfig().(*Config)
			cfg.Filename = filename
			cfg.RetryOnFailure.Enabled = true
			cfg.WaitForTokenFile = true

			bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
			require.NotNil(t, bauth)
			require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
			defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

			assert.Len(t, bauth.authorizationValues(), len(tt.valid))
			for _, token := range tt.valid {
				_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + token}})
				assert.NoError(t, err, "token %q must be accepted", token)
			}
			for _, token := range tt.invalid {
				_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + token}})
				assert.Error(t, err, "token %q must be rejected", token)
			}
		})
	}
}

func TestBearerTokenFileWithLongLines(t *testing.T) {
	long := strings.Repeat("x", 100*1024)
	filename := filepath.Join(t.TempDir(), "tokens")
	require.NoError(t, os.WriteFile(filename, []byte("token1\n# "+long+"\r\ntoken2\r\n"+long+"\ntoken3"), 0o600))

	cfg := createDefaultConfig().(*Config)
	cfg.Filename = filename
	cfg.RetryOnFailure.Enabled = true
	cfg.WaitForTokenFile = true

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	require.NotNil(t, bauth)
	require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

	assert.Len(t, bauth.authorizationValues(), 4)
	for _, token := range []string{"token1", "token2", long, "token3"} {
		_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + token}})
		assert.NoError(t, err, "token of %d bytes must be accepted", len(token))
	}
}

func TestBearerTokensTrimmedAndBlankEntriesIgnored(t *testing.T) {
	for _, scheme := range []string{"Bearer", ""} {
		t.Run("scheme="+scheme, func(t *testing.T) {
			cfg := createDefaultConfig().(*Config)
			cfg.Scheme = scheme
			cfg.Tokens = []configopaque.String{"", " \n", " token1\n", "token2"}

			bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
			require.NotNil(t, bauth)
			require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))

			prefix := ""
			if scheme != "" {
				prefix = scheme + " "
			}
			// The first non-blank entry is sent as a client.
			assert.Equal(t, prefix+"token1", bauth.authorizationValue())
			for _, value := range []string{prefix + "token1", prefix + "token2"} {
				_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {value}})
				assert.NoError(t, err, "rejected %q", value)
			}
			for _, value := range []string{prefix, prefix + " \n", "", "Bearer "} {
				_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {value}})
				assert.Error(t, err, "authenticated with %q", value)
			}

			assert.NoError(t, bauth.Shutdown(t.Context()))
		})
	}
}

func TestBearerTokensAllBlank(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Tokens = []configopaque.String{"", " "}

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	require.NotNil(t, bauth)
	require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))

	assert.Empty(t, bauth.authorizationValue())
	for _, value := range []string{"Bearer ", "Bearer", "Bearer  ", ""} {
		_, err := bauth.Authenticate(t.Context(), map[string][]string{"authorization": {value}})
		assert.Error(t, err, "authenticated with %q", value)
	}
	_, err := bauth.Token(t.Context())
	assert.Error(t, err)

	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerTokenAuthToken(t *testing.T) {
	t.Run("inline token", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.BearerToken = "sometoken"

		bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
		require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
		defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

		token, err := bauth.Token(t.Context())
		require.NoError(t, err)
		// The scheme is an HTTP concern and must not leak into the token.
		assert.Equal(t, "sometoken", token.AccessToken)
	})

	t.Run("multiple tokens returns the first", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.Tokens = []configopaque.String{"first", "second"}

		bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
		require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
		defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

		token, err := bauth.Token(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "first", token.AccessToken)
	})

	t.Run("token file is parsed and refreshed", func(t *testing.T) {
		filename := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(filename, []byte("filetoken # primary\n"), 0o600))

		cfg := createDefaultConfig().(*Config)
		cfg.Filename = filename

		bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
		require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
		defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

		// Start reads the file asynchronously, so wait for the token to show up.
		// Comments must be stripped, and the whole file must not be returned verbatim.
		requireTokenEventually(t, bauth, "filetoken")

		require.NoError(t, os.WriteFile(filename, []byte("rotated\n"), 0o600))
		requireTokenEventually(t, bauth, "rotated")
	})

	t.Run("no token available", func(t *testing.T) {
		bauth := newBearerTokenAuth(createDefaultConfig().(*Config), zaptest.NewLogger(t))
		require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
		defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

		token, err := bauth.Token(t.Context())
		assert.EqualError(t, err, "no bearer token available")
		assert.Nil(t, token)
	})
}

func TestBearerTokensIgnoredWhenFilenameIsSet(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "tokens")
	require.NoError(t, os.WriteFile(filename, []byte("filetoken1\nfiletoken2\n"), 0o600))

	cfg := createDefaultConfig().(*Config)
	cfg.Tokens = []configopaque.String{"ignoredtoken1", "ignoredtoken2"}
	cfg.Filename = filename
	require.NoError(t, cfg.Validate())

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { assert.NoError(t, bauth.Shutdown(t.Context())) }()

	authenticate := func(token string) error {
		_, err := bauth.Authenticate(t.Context(), map[string][]string{"Authorization": {"Bearer " + token}})
		return err
	}

	// Start reads the file asynchronously, so wait for the tokens to show up.
	requireTokenEventually(t, bauth, "filetoken1")
	assert.NoError(t, authenticate("filetoken1"))
	assert.NoError(t, authenticate("filetoken2"))
	assert.Error(t, authenticate("ignoredtoken1"))
	assert.Error(t, authenticate("ignoredtoken2"))

	// The file is watched, so a token removed from it is no longer accepted.
	require.NoError(t, os.WriteFile(filename, []byte("filetoken2\n"), 0o600))
	requireTokenEventually(t, bauth, "filetoken2")
	assert.Error(t, authenticate("filetoken1"))
	assert.NoError(t, authenticate("filetoken2"))
	assert.Error(t, authenticate("ignoredtoken1"))
}

func requireTokenEventually(t *testing.T, bauth *bearerTokenAuth, expected string) {
	t.Helper()
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		token, err := bauth.Token(t.Context())
		if !assert.NoError(c, err) {
			return
		}
		assert.Equal(c, expected, token.AccessToken)
	}, 5*time.Second, 50*time.Millisecond)
}

func TestBearerStartWithRetryOnFailure(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "delayed.token")

	cfg := createDefaultConfig().(*Config)
	cfg.Filename = tokenPath
	cfg.RetryOnFailure = credentialsfile.RetryOnFailureConfig{
		Enabled:    true,
		MaxRetries: 0, // indefinitely
		Interval:   100 * time.Millisecond,
	}

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	assert.NotNil(t, bauth)

	// Start must not block on the retry loop: it returns immediately while the
	// resolver retries reading the file in the background.
	assert.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))

	// Create the file after a delay so the watcher has to retry.
	time.Sleep(250 * time.Millisecond)
	require.NoError(t, os.WriteFile(tokenPath, []byte("delayed-token"), 0o600))

	// The token becomes available once the retry loop picks up the new file.
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, "Bearer delayed-token", bauth.authorizationValue())
	}, 5*time.Second, 50*time.Millisecond)

	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerStartWithRetryOnFailureGivesUp(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Filename = filepath.Join(t.TempDir(), "never-appears.token")
	cfg.RetryOnFailure = credentialsfile.RetryOnFailureConfig{
		Enabled:    true,
		MaxRetries: 2,
		Interval:   50 * time.Millisecond,
	}

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	assert.NotNil(t, bauth)

	host := newStatusRecordingHost()

	// Start returns nil even though the file never appears; the failure is
	// reported asynchronously as a component status event.
	assert.NoError(t, bauth.Start(t.Context(), host))

	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		ev := host.lastEvent()
		if assert.NotNil(c, ev) {
			assert.Equal(c, componentstatus.StatusPermanentError, ev.Status())
			assert.Error(c, ev.Err())
		}
	}, 5*time.Second, 50*time.Millisecond)

	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerStartWaitsForTokenFileUntilItAppears(t *testing.T) {
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "delayed.token")

	cfg := createDefaultConfig().(*Config)
	cfg.Filename = tokenPath
	cfg.RetryOnFailure = credentialsfile.RetryOnFailureConfig{
		Enabled:    true,
		MaxRetries: 50,
		Interval:   50 * time.Millisecond,
	}
	cfg.WaitForTokenFile = true
	require.NoError(t, cfg.Validate())

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	assert.NotNil(t, bauth)

	// Create the file from a goroutine after a delay. Start must block until the
	// file appears, so once Start returns the token is already available.
	go func() {
		time.Sleep(200 * time.Millisecond)
		assert.NoError(t, os.WriteFile(tokenPath, []byte("delayed-token"), 0o600))
	}()

	require.NoError(t, bauth.Start(t.Context(), componenttest.NewNopHost()))

	assert.Equal(t, "Bearer delayed-token", bauth.authorizationValue())
	assert.NoError(t, bauth.Shutdown(t.Context()))
}

func TestBearerStartWaitForTokenFileReturnsErrorWhenExhausted(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Filename = filepath.Join(t.TempDir(), "never-appears.token")
	cfg.RetryOnFailure = credentialsfile.RetryOnFailureConfig{
		Enabled:    true,
		MaxRetries: 2,
		Interval:   50 * time.Millisecond,
	}
	cfg.WaitForTokenFile = true
	require.NoError(t, cfg.Validate())

	bauth := newBearerTokenAuth(cfg, zaptest.NewLogger(t))
	assert.NotNil(t, bauth)

	err := bauth.Start(t.Context(), componenttest.NewNopHost())
	require.Error(t, err)
	assert.NoError(t, bauth.Shutdown(t.Context()))
}

// statusRecordingHost is a component.Host that records the last reported
// component status event, implementing the componentstatus.Reporter interface.
type statusRecordingHost struct {
	component.Host

	mu     sync.Mutex
	events []*componentstatus.Event
}

func newStatusRecordingHost() *statusRecordingHost {
	return &statusRecordingHost{Host: componenttest.NewNopHost()}
}

func (h *statusRecordingHost) Report(e *componentstatus.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, e)
}

func (h *statusRecordingHost) lastEvent() *componentstatus.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) == 0 {
		return nil
	}
	return h.events[len(h.events)-1]
}
