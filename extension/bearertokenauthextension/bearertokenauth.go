// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package bearertokenauthextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/bearertokenauthextension"

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.uber.org/zap"
	"golang.org/x/oauth2"
	"google.golang.org/grpc/credentials"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/internal/credentialsfile"
)

var _ credentials.PerRPCCredentials = (*perRPCAuth)(nil)

// PerRPCAuth is a gRPC credentials.PerRPCCredentials implementation that returns an 'authorization' header.
type perRPCAuth struct {
	auth *bearerTokenAuth
}

// GetRequestMetadata returns the request metadata to be used with the RPC.
func (c *perRPCAuth) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{strings.ToLower(c.auth.header): c.auth.authorizationValue()}, nil
}

// RequireTransportSecurity always returns true for this implementation. Passing bearer tokens in plain-text connections is a bad idea.
func (*perRPCAuth) RequireTransportSecurity() bool {
	return true
}

var (
	_ extension.Extension      = (*bearerTokenAuth)(nil)
	_ extensionauth.Server     = (*bearerTokenAuth)(nil)
	_ extensionauth.HTTPClient = (*bearerTokenAuth)(nil)
	_ extensionauth.GRPCClient = (*bearerTokenAuth)(nil)
)

// BearerTokenAuth is an implementation of extensionauth interfaces. It embeds a static authorization "bearer" token in every rpc call.
type bearerTokenAuth struct {
	header                    string
	scheme                    string
	authorizationValuesAtomic atomic.Pointer[[]string]
	// tokensAtomic holds the same tokens as authorizationValuesAtomic, without
	// the scheme prefix, for consumers that need the bare token.
	tokensAtomic atomic.Value

	tokenResolver credentialsfile.ValueResolver
	logger        *zap.Logger

	// waitForTokenFile makes Start block until the token file is read
	// successfully (respecting the retry budget) instead of retrying in the
	// background. See Config.WaitForTokenFile.
	waitForTokenFile bool

	// startOnce guards Start so the resolver is started at most once.
	startOnce sync.Once
	// startWG tracks the background resolver Start goroutine. Shutdown waits on
	// it so it does not race the resolver's own start-up.
	startWG sync.WaitGroup
}

func newBearerTokenAuth(cfg *Config, logger *zap.Logger) *bearerTokenAuth {
	a := &bearerTokenAuth{
		header:           cfg.Header,
		scheme:           cfg.Scheme,
		logger:           logger,
		waitForTokenFile: cfg.WaitForTokenFile,
	}

	var inlineTokens []configopaque.String
	switch {
	// currently we allow a user to set token or tokens together with filename, and document that the filename takes precedence
	case len(cfg.Tokens) > 0 && cfg.Filename == "":
		inlineTokens = cfg.Tokens
	case cfg.BearerToken != "" && cfg.Filename == "":
		inlineTokens = []configopaque.String{cfg.BearerToken}
	}
	if inlineTokens != nil {
		tokens := make([]string, 0, len(inlineTokens))
		for _, token := range inlineTokens {
			if trimmed := strings.TrimSpace(string(token)); trimmed != "" {
				tokens = append(tokens, trimmed)
			}
		}
		a.setAuthorizationValues(tokens)
		return a
	}

	if cfg.Filename != "" && (cfg.BearerToken != "" || len(cfg.Tokens) > 0) {
		logger.Warn("a filename is specified. Configured token(s) is ignored!")
	}

	// Create token resolver for the token file
	if cfg.Filename != "" {
		resolver, err := credentialsfile.NewValueResolver(
			"",
			cfg.Filename,
			logger,
			credentialsfile.WithOnChange(func(_ string) {
				logger.Info("refresh token", zap.String("filename", cfg.Filename))
				a.updateAuthorizationValues()
			}),
			credentialsfile.WithClearOnEmpty(),
			credentialsfile.WithRetry(cfg.RetryOnFailure),
		)
		if err != nil {
			logger.Error("failed to create token resolver", zap.Error(err))
			return a
		}
		a.tokenResolver = resolver
		// Initialize token values
		a.updateAuthorizationValues()
	}

	return a
}

// Start of BearerTokenAuth does nothing and returns nil if no filename
// is specified. Otherwise a routine is started to monitor the file containing
// the token to be transferred.
//
// When WaitForTokenFile is enabled, Start blocks until the token file is read
// successfully (respecting the retry budget) and returns an error if it cannot
// be read, so collector startup fails. Otherwise the resolver is started in the
// background and read failures are reported asynchronously as a component
// status event.
func (b *bearerTokenAuth) Start(ctx context.Context, host component.Host) error {
	if b.tokenResolver == nil {
		return nil
	}

	var startErr error
	b.startOnce.Do(func() {
		if b.waitForTokenFile {
			// Block until the token file is read or the retry budget is exhausted.
			startErr = b.tokenResolver.Start(ctx)
			return
		}
		b.startWG.Go(func() {
			if err := b.tokenResolver.Start(ctx); err != nil {
				b.logger.Error("failed to start token resolver", zap.Error(err))
				componentstatus.ReportStatus(host, componentstatus.NewPermanentErrorEvent(err))
			}
		})
	})

	return startErr
}

// updateAuthorizationValues parses the content of the token file, as described
// under "Token File Format" in the README, and stores the tokens it contains.
func (b *bearerTokenAuth) updateAuthorizationValues() {
	if b.tokenResolver == nil {
		return
	}

	tokenData := b.tokenResolver.Value()
	var validTokens []string
	scanner := bufio.NewScanner(bytes.NewReader([]byte(tokenData)))
	for scanner.Scan() {
		// A UTF-8 byte order mark at the start of a line is ignored, as some
		// editors and tools write one at the start of a file.
		line := strings.TrimPrefix(scanner.Text(), "\ufeff")

		// Split by whitespace (spaces, tabs, etc.)
		// strings.Fields handles leading/trailing whitespace and multiple spaces automatically.
		parts := strings.Fields(line)

		// If the line was empty, skip it.
		if len(parts) == 0 {
			continue
		}

		// If the line began with a comment token, the entire line is treated as a comment.
		if strings.HasPrefix(parts[0], "#") {
			b.logger.Debug("bearer token file comment line detected", zap.String("line", line))
			continue
		}
		// Otherwise, the first part of the line is treated as the token.
		// Everything else is treated as a comment/ignored.
		validTokens = append(validTokens, parts[0])
	}
	b.setAuthorizationValues(validTokens)
}

func (b *bearerTokenAuth) setAuthorizationValues(tokens []string) {
	values := make([]string, len(tokens))
	for i, token := range tokens {
		if b.scheme != "" {
			values[i] = b.scheme + " " + token
		} else {
			values[i] = token
		}
	}
	b.authorizationValuesAtomic.Store(&values)
	b.tokensAtomic.Store(tokens)
}

// authorizationValues returns the Authorization header/metadata values
// to set for client auth, and expected values for server auth.
func (b *bearerTokenAuth) authorizationValues() []string {
	values := b.authorizationValuesAtomic.Load()
	if values == nil {
		return nil
	}
	return *values
}

// authorizationValue returns the first Authorization header/metadata value
// to set for client auth, and expected value for server auth.
func (b *bearerTokenAuth) authorizationValue() string {
	values := b.authorizationValues()
	if len(values) > 0 {
		return values[0] // Return the first token
	}
	return ""
}

// Token returns the first configured token, without the scheme, so the extension
// can be used as an OAuth2 token source (e.g. Kafka `oauthbearer_token_source`).
// It implements oauth2clientauthextension.ContextTokenSource interface.
func (b *bearerTokenAuth) Token(context.Context) (*oauth2.Token, error) {
	tokens, _ := b.tokensAtomic.Load().([]string)
	if len(tokens) == 0 || tokens[0] == "" {
		return nil, errors.New("no bearer token available")
	}
	return &oauth2.Token{AccessToken: tokens[0]}, nil
}

// Shutdown of BearerTokenAuth does nothing and returns nil
func (b *bearerTokenAuth) Shutdown(_ context.Context) error {
	// Wait for the background Start goroutine to finish so we don't race the
	// resolver's own start-up when tearing it down.
	b.startWG.Wait()
	if b.tokenResolver != nil {
		return b.tokenResolver.Shutdown()
	}
	return nil
}

// PerRPCCredentials returns PerRPCAuth an implementation of credentials.PerRPCCredentials that
func (b *bearerTokenAuth) PerRPCCredentials() (credentials.PerRPCCredentials, error) {
	return &perRPCAuth{
		auth: b,
	}, nil
}

// RoundTripper is not implemented by BearerTokenAuth
func (b *bearerTokenAuth) RoundTripper(base http.RoundTripper) (http.RoundTripper, error) {
	return &bearerAuthRoundTripper{
		header:        b.header,
		baseTransport: base,
		auth:          b,
	}, nil
}

// Authenticate checks whether the given context contains valid auth data. Validates tokens from clients trying to access the service (incoming requests)
func (b *bearerTokenAuth) Authenticate(ctx context.Context, headers map[string][]string) (context.Context, error) {
	// Use canonical header key to match how Go's HTTP server stores headers
	auth, ok := headers[http.CanonicalHeaderKey(b.header)]

	// Also check lower-case header key to support gRPC metadata format
	if !ok {
		auth, ok = headers[strings.ToLower(b.header)]
	}

	if !ok || len(auth) == 0 {
		return ctx, fmt.Errorf("missing or empty authorization header: %s", b.header)
	}
	token := auth[0] // Extract token from authorization header
	expectedTokens := b.authorizationValues()
	for _, expectedToken := range expectedTokens {
		if subtle.ConstantTimeCompare([]byte(expectedToken), []byte(token)) == 1 {
			return ctx, nil // Authentication successful, token is valid
		}
	}
	return ctx, errors.New("provided authorization does not match expected scheme or token") // Token is invalid
}

// BearerAuthRoundTripper intercepts and adds Bearer token Authorization headers to each http request.
type bearerAuthRoundTripper struct {
	header        string
	baseTransport http.RoundTripper
	auth          *bearerTokenAuth
}

// RoundTrip modifies the original request and adds Bearer token Authorization headers. Incoming requests support multiple tokens, but outgoing requests only use one.
func (interceptor *bearerAuthRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req2 := req.Clone(req.Context())
	if req2.Header == nil {
		req2.Header = make(http.Header)
	}
	req2.Header.Set(interceptor.header, interceptor.auth.authorizationValue())
	return interceptor.baseTransport.RoundTrip(req2)
}
