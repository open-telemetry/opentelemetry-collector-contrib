// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureauthextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/azureauthextension"

import (
	"context"
	"crypto"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/coreos/go-oidc/v3/oidc"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.uber.org/zap"
	"golang.org/x/oauth2"
	"google.golang.org/grpc/credentials"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/dbauth"
)

var (
	errServerAuthConfigRequired = errors.New("azure_auth server authentication requires server.issuer_url and server.audience")
	errInvalidToken             = errors.New("unauthorized: invalid token")
)

type configServer struct {
	issuerURL string
	audience  string
}

type tokenVerifier interface {
	Verify(context.Context, string) error
}

type oidcTokenVerifier struct {
	verifier *oidc.IDTokenVerifier
}

func (v *oidcTokenVerifier) Verify(ctx context.Context, rawToken string) error {
	_, err := v.verifier.Verify(ctx, rawToken)
	return err
}

type authenticator struct {
	credential azcore.TokenCredential
	logger     *zap.Logger
	scopes     []string
	server     configServer
	verifier   tokenVerifier
}

type tokenSource interface {
	Token(context.Context) (*oauth2.Token, error)
}

var (
	_ extension.Extension      = (*authenticator)(nil)
	_ extensionauth.HTTPClient = (*authenticator)(nil)
	_ extensionauth.GRPCClient = (*authenticator)(nil)
	_ extensionauth.Server     = (*authenticator)(nil)
	_ azcore.TokenCredential   = (*authenticator)(nil)
	_ dbauth.Provider          = (*authenticator)(nil)
	_ tokenSource              = (*authenticator)(nil)
)

const defaultDatabaseScope = "https://database.windows.net/.default"

func newAzureAuthenticator(cfg *Config, logger *zap.Logger) (*authenticator, error) {
	var credential azcore.TokenCredential
	var err error
	failMsg := "failed to create authenticator using"

	if cfg.UseDefault {
		if credential, err = azidentity.NewDefaultAzureCredential(nil); err != nil {
			return nil, fmt.Errorf("%s default identity: %w", failMsg, err)
		}
	}

	if cfg.Workload.HasValue() {
		workload := cfg.Workload.Get()
		if credential, err = azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
			ClientID:      workload.ClientID,
			TenantID:      workload.TenantID,
			TokenFilePath: workload.FederatedTokenFile,
		}); err != nil {
			return nil, fmt.Errorf("%s workload identity: %w", failMsg, err)
		}
	}

	if cfg.Managed.HasValue() {
		managed := cfg.Managed.Get()
		clientID := managed.ClientID
		var options *azidentity.ManagedIdentityCredentialOptions
		if clientID != "" {
			options = &azidentity.ManagedIdentityCredentialOptions{
				ID: azidentity.ClientID(clientID),
			}
		}
		if credential, err = azidentity.NewManagedIdentityCredential(options); err != nil {
			return nil, fmt.Errorf("%s managed identity: %w", failMsg, err)
		}
	}

	if cfg.ServicePrincipal.HasValue() {
		servicePrincipal := cfg.ServicePrincipal.Get()
		if servicePrincipal.ClientCertificatePath != "" {
			cert, privateKey, errParse := getCertificateAndKey(servicePrincipal.ClientCertificatePath)
			if errParse != nil {
				return nil, fmt.Errorf("%s service principal with certificate: %w", failMsg, errParse)
			}

			if credential, err = azidentity.NewClientCertificateCredential(
				servicePrincipal.TenantID,
				servicePrincipal.ClientID,
				[]*x509.Certificate{cert},
				privateKey,
				nil,
			); err != nil {
				return nil, fmt.Errorf("%s service principal with certificate: %w", failMsg, err)
			}
		}
		if servicePrincipal.ClientSecret != "" {
			if credential, err = azidentity.NewClientSecretCredential(
				servicePrincipal.TenantID,
				servicePrincipal.ClientID,
				string(servicePrincipal.ClientSecret),
				nil,
			); err != nil {
				return nil, fmt.Errorf("%s service principal with secret: %w", failMsg, err)
			}
		}
	}

	serverCfg := configServer{}
	if cfg.Server.HasValue() {
		s := cfg.Server.Get()
		serverCfg = configServer{
			issuerURL: s.IssuerURL,
			audience:  s.Audience,
		}
	}

	return &authenticator{
		credential: credential,
		logger:     logger,
		scopes:     cfg.Scopes,
		server:     serverCfg,
	}, nil
}

// getCertificateAndKey from the file
func getCertificateAndKey(filename string) (*x509.Certificate, crypto.PrivateKey, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, nil, fmt.Errorf("could not read the certificate file: %w", err)
	}

	certs, privateKey, err := azidentity.ParseCertificates(data, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse certificates: %w", err)
	}

	return certs[0], privateKey, nil
}

func (a *authenticator) Start(ctx context.Context, _ component.Host) error {
	if a.server.issuerURL == "" || a.server.audience == "" {
		return nil
	}

	provider, err := oidc.NewProvider(ctx, a.server.issuerURL)
	if err != nil {
		return fmt.Errorf("azure_auth: failed to initialize OIDC provider for %q: %w", a.server.issuerURL, err)
	}
	a.verifier = &oidcTokenVerifier{
		verifier: provider.Verifier(&oidc.Config{
			ClientID: a.server.audience,
		}),
	}
	return nil
}

func (*authenticator) Shutdown(context.Context) error {
	return nil
}

// GetToken returns an access token with a valid token for authorization.
// Implements tokenSource interface.
func (a *authenticator) GetToken(ctx context.Context, options policy.TokenRequestOptions) (azcore.AccessToken, error) {
	if a.credential == nil {
		// This is not expected, since creating a new authenticator
		// instance returns error if the supported credentials fail
		// to initialize, and any unexpected ones should be prevented
		// from validating the config.
		return azcore.AccessToken{}, errors.New("unexpected: credentials were not initialized")
	}
	return a.credential.GetToken(ctx, options)
}

// GetCredential implements dbauth.Provider for connection-oriented database
// components. The scope belongs to this provider so Azure cloud-specific scopes
// can be configured on azure_auth rather than pinned by the database receiver.
func (a *authenticator) GetCredential(ctx context.Context, _ dbauth.Request) (*dbauth.Credential, error) {
	scopes := a.scopes
	if len(scopes) == 0 {
		scopes = []string{defaultDatabaseScope}
	}
	token, err := a.GetToken(ctx, policy.TokenRequestOptions{Scopes: scopes})
	if err != nil {
		return nil, err
	}
	return &dbauth.Credential{
		Secret:   token.Token,
		NotAfter: &token.ExpiresOn,
	}, nil
}

// Token returns an access token with a valid token for authorization.
// Implements oauth2.TokenSource interface.
func (a *authenticator) Token(ctx context.Context) (*oauth2.Token, error) {
	opts := policy.TokenRequestOptions{
		Scopes: a.scopes,
	}
	token, err := a.credential.GetToken(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &oauth2.Token{
		AccessToken: token.Token,
		Expiry:      token.ExpiresOn,
		TokenType:   "Bearer",
	}, nil
}

func getHeaderValue(header string, headers map[string][]string) (string, error) {
	value, ok := headers[header]
	if !ok {
		value, ok = headers[strings.ToLower(header)]
	}
	if !ok {
		return "", fmt.Errorf("missing %q header", header)
	}
	if len(value) == 0 {
		return "", fmt.Errorf("empty %q header", header)
	}
	return value[0], nil
}

// getTokenForHost will request an access token based on a scope
// computed from the host value. It will return the token value
// or an error if request failed.
func (a *authenticator) getTokenForHost(ctx context.Context, host string) (string, error) {
	options := policy.TokenRequestOptions{
		Scopes: []string{
			// Example: if host is "management.azure.com", then the scope to get the
			// token will be "https://management.azure.com/.default".
			// See default scope: https://learn.microsoft.com/en-us/entra/identity-platform/scopes-oidc#the-default-scope.
			fmt.Sprintf("https://%s/.default", host),
		},
	}

	if len(a.scopes) > 0 {
		options.Scopes = a.scopes
	}

	token, err := a.credential.GetToken(ctx, options)
	if err != nil {
		return "", err
	}
	return token.Token, nil
}

func (a *authenticator) Authenticate(ctx context.Context, headers map[string][]string) (context.Context, error) {
	// See request header: https://learn.microsoft.com/en-us/rest/api/azure/#request-header
	auth, err := getHeaderValue("Authorization", headers)
	if err != nil {
		return ctx, err
	}

	authFormat := strings.Split(auth, " ")
	if len(authFormat) != 2 {
		return ctx, errors.New(`authorization header does not follow expected format "Bearer <Token>"`)
	}
	if authFormat[0] != "Bearer" {
		return ctx, fmt.Errorf(`expected "Bearer" as schema, got %q`, authFormat[0])
	}
	if a.verifier == nil {
		return ctx, errServerAuthConfigRequired
	}

	if err = a.verifier.Verify(ctx, authFormat[1]); err != nil {
		// The verifier's error can carry the key endpoint's URL, address and
		// response. It is logged and must not be returned to the client.
		a.logger.Warn("Authentication failed: token verification failed", zap.Error(err))
		return ctx, errInvalidToken
	}

	return ctx, nil
}

func (a *authenticator) RoundTripper(base http.RoundTripper) (http.RoundTripper, error) {
	return &roundTripper{
		base: base,
		auth: a,
	}, nil
}

// PerRPCCredentials returns gRPC per-RPC credentials that add the Azure bearer
// token to outgoing gRPC requests.
func (a *authenticator) PerRPCCredentials() (credentials.PerRPCCredentials, error) {
	return &perRPCCredentials{auth: a}, nil
}

type perRPCCredentials struct {
	auth *authenticator
}

var _ credentials.PerRPCCredentials = (*perRPCCredentials)(nil)

// GetRequestMetadata adds the bearer token for the target host as the gRPC
// authorization metadata. The audience passed by gRPC is a URI such as
// https://management.azure.com/v1/traces, so the host is taken from its first
// component.
func (c *perRPCCredentials) GetRequestMetadata(ctx context.Context, uri ...string) (map[string]string, error) {
	ri, _ := credentials.RequestInfoFromContext(ctx)
	if err := credentials.CheckSecurityLevel(ri.AuthInfo, credentials.PrivacyAndIntegrity); err != nil {
		return nil, fmt.Errorf("unable to transfer PerRPCCredentials: %w", err)
	}

	host, err := hostFromAudience(uri)
	if err != nil {
		return nil, err
	}

	token, err := c.auth.getTokenForHost(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("azure_auth: failed to get token: %w", err)
	}
	return map[string]string{
		"authorization": "Bearer " + token,
	}, nil
}

// RequireTransportSecurity indicates whether the credentials require transport
// security.
func (*perRPCCredentials) RequireTransportSecurity() bool {
	return true
}

func hostFromAudience(uri []string) (string, error) {
	if len(uri) == 0 || strings.TrimSpace(uri[0]) == "" {
		return "", errors.New("azure_auth: gRPC request has no audience URI")
	}
	raw := uri[0]
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("azure_auth: failed to parse gRPC audience %q: %w", raw, err)
	}
	if u.Hostname() == "" && !strings.Contains(raw, "://") {
		// Also accept a bare host or host:port when no scheme is present.
		u, err = url.Parse("https://" + raw)
		if err != nil {
			return "", fmt.Errorf("azure_auth: failed to parse gRPC audience %q: %w", raw, err)
		}
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("azure_auth: gRPC audience %q has no host", raw)
	}
	return host, nil
}

type roundTripper struct {
	base http.RoundTripper
	auth *authenticator
}

var _ http.RoundTripper = (*roundTripper)(nil)

func (r *roundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	req := request.Clone(request.Context())

	host := req.Host
	if host == "" {
		if req.URL == nil {
			return nil, errors.New("unexpected nil request URL")
		}
		host = req.URL.Host
		if host == "" {
			return nil, errors.New("unexpected empty Host in request URL")
		}
	}

	token, err := r.auth.getTokenForHost(req.Context(), host)
	if err != nil {
		return nil, fmt.Errorf("azure_auth: failed to get token: %w", err)
	}
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))

	return r.base.RoundTrip(req)
}
