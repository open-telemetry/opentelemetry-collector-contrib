// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oidcauthextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/oidcauthextension"

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/fsnotify/fsnotify"
	"github.com/go-jose/go-jose/v4"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.uber.org/multierr"
	"go.uber.org/zap"
)

var (
	_ extension.Extension  = (*oidcExtension)(nil)
	_ extensionauth.Server = (*oidcExtension)(nil)
)

type providerContainer struct {
	providerCfg ProviderCfg
	claimRules  []claimMatcher
	provider    *oidc.Provider
	verifier    *oidc.IDTokenVerifier
	verifierMu  sync.RWMutex // protects verifier for hot-reload
	verifierCfg *oidc.Config // stored for recreating verifier on reload
	client      *http.Client
	transport   *http.Transport
}

func (pc *providerContainer) Verify(ctx context.Context, raw string) (*oidc.IDToken, error) {
	var verifier *oidc.IDTokenVerifier

	// No need to grab the lock, we aren't hot-reloading from a file.
	if pc.providerCfg.PublicKeysFile == "" {
		verifier = pc.verifier
	} else {
		pc.verifierMu.RLock()
		verifier = pc.verifier
		pc.verifierMu.RUnlock()
	}

	return verifier.Verify(ctx, raw)
}

func (pc *providerContainer) refreshPublicKeysFile() error {
	publicKeys, err := parseJWKSFile(pc.providerCfg.PublicKeysFile)
	if err != nil {
		return err
	}

	keySet := &oidc.StaticKeySet{}
	supportedAlgs := []string{}
	for _, pk := range publicKeys {
		keySet.PublicKeys = append(keySet.PublicKeys, pk.publicKey)
		for _, a := range pk.supportedAlgorithms {
			// jose.SignatureAlgorithm actually is a string.
			supportedAlgs = append(supportedAlgs, string(a))
		}
	}

	// Build the new verifier from a copy of the stored config: the
	// verifier being replaced retains a pointer to the config it was
	// created with, and concurrent Verify calls read from it, so
	// mutating the stored config in place is a data race.
	verifierCfg := *pc.verifierCfg
	verifierCfg.SupportedSigningAlgs = supportedAlgs

	pc.verifierMu.Lock()
	pc.verifier = oidc.NewVerifier(pc.providerCfg.IssuerURL, keySet, &verifierCfg)
	pc.verifierMu.Unlock()

	return nil
}

type oidcExtension struct {
	cfg *Config

	providerContainers map[string]*providerContainer
	logger             *zap.Logger
	shutdownCH         chan struct{}
	shutdownOnce       sync.Once
}

var (
	errNoAudienceProvided                = errors.New("no Audience provided for the OIDC configuration")
	errNoIssuerURL                       = errors.New("no IssuerURL provided for the OIDC configuration")
	errIgnoreIssuerMultiProvider         = errors.New("ignore_issuer cannot be true when multiple providers are configured")
	errInvalidAuthenticationHeaderFormat = errors.New("invalid authorization header format")
	errFailedToObtainClaimsFromToken     = errors.New("failed to get the subject from the token issued by the OIDC provider")
	errClaimNotFound                     = errors.New("username claim from the OIDC configuration not found on the token returned by the OIDC provider")
	errUsernameNotString                 = errors.New("the username returned by the OIDC provider isn't a regular string")
	errGroupsClaimNotFound               = errors.New("groups claim from the OIDC configuration not found on the token returned by the OIDC provider")
	errNotAuthenticated                  = errors.New("authentication didn't succeed")
	errNegativeHTTPTimeout               = errors.New("http_timeout must not be negative")
	errNoSupportedKeys                   = errors.New("file contains no supported keys (supported types are RSA, ECDSA, and ED25519)")
)

func newExtension(cfg *Config, logger *zap.Logger) extension.Extension {
	if cfg.Attribute == "" {
		cfg.Attribute = defaultAttribute
	}

	if cfg.hasLegacySingleProvider() {
		logger.Warn("The single-provider OIDC configuration is deprecated and will be removed in a future release. Use 'providers' instead.")
	}

	return &oidcExtension{
		cfg:                cfg,
		logger:             logger,
		providerContainers: make(map[string]*providerContainer),
	}
}

func (e *oidcExtension) Start(ctx context.Context, _ component.Host) error {
	var errs error
	providerConfigs := e.cfg.getProviderConfigs()
	for i := range providerConfigs {
		errs = multierr.Append(errs, e.processProviderConfig(ctx, providerConfigs[i]))
	}
	if errs != nil {
		return fmt.Errorf("failed to get configuration from at least one configured auth server: %w", errs)
	}

	// Start file watchers for providers with JWKS files
	if err := e.startFileWatchers(ctx); err != nil {
		return fmt.Errorf("failed to start file watchers: %w", err)
	}

	return nil
}

func (e *oidcExtension) Shutdown(context.Context) error {
	// Signal file watchers to stop
	e.shutdownOnce.Do(func() {
		if e.shutdownCH != nil {
			close(e.shutdownCH)
		}
	})

	for _, p := range e.providerContainers {
		if p.client != nil {
			p.client.CloseIdleConnections()
		}
		if p.transport != nil {
			p.transport.CloseIdleConnections()
		}
	}

	return nil
}

// authenticate checks whether the given context contains valid auth data. Successfully authenticated calls will always return a nil error and a context with the auth data.
func (e *oidcExtension) Authenticate(ctx context.Context, headers map[string][]string) (context.Context, error) {
	clInfo := client.FromContext(ctx)
	clientIP := "unknown"
	if clInfo.Addr != nil {
		clientIP = clInfo.Addr.String()
	}

	var authHeaders []string
	for k, v := range headers {
		if strings.EqualFold(k, e.cfg.Attribute) {
			authHeaders = v
			break
		}
	}
	if len(authHeaders) == 0 {
		e.logger.Warn("Authentication failed: missing or empty header",
			zap.String("client_ip", clientIP),
			zap.Error(errNotAuthenticated),
		)
		return ctx, errNotAuthenticated
	}

	// we only use the first header, if multiple values exist
	parts := strings.Split(authHeaders[0], " ")
	if len(parts) != 2 {
		e.logger.Warn("Authentication failed: invalid header format",
			zap.String("client_ip", clientIP),
			zap.Error(errInvalidAuthenticationHeaderFormat),
		)
		return ctx, errInvalidAuthenticationHeaderFormat
	}

	raw := parts[1]
	unverifiedIssuer, err := getIssuerFromUnverifiedJWT(raw)
	if err != nil {
		e.logger.Warn("Authentication failed: could not parse issuer from token",
			zap.String("client_ip", clientIP),
			zap.Error(err),
		)
		return ctx, fmt.Errorf("failed to parse the token: %w", err)
	}
	pc, err := e.resolveProvider(unverifiedIssuer)
	if err != nil {
		e.logger.Warn("Authentication failed: could not resolve provider",
			zap.String("client_ip", clientIP),
			zap.String("issuer", unverifiedIssuer),
			zap.Error(err),
		)
		return ctx, fmt.Errorf("failed to resolve OIDC provider for the issuer %q: %w", unverifiedIssuer, err)
	}

	idToken, err := pc.Verify(ctx, raw)
	if err != nil {
		e.logger.Warn("Authentication failed: token verification failed",
			zap.String("client_ip", clientIP),
			zap.String("issuer", unverifiedIssuer),
			zap.Error(err),
		)
		return ctx, fmt.Errorf("failed to verify token: %w", err)
	}

	claims := map[string]any{}
	if err = idToken.Claims(&claims); err != nil {
		// currently, this isn't a valid condition, the Verify call a few lines above
		// will already attempt to parse the payload as a json and set it as the claims
		// for the token. As we are using a map to hold the claims, there's no way to fail
		// to read the claims. It could fail if we were using a custom struct. Instead of
		// swallowing the error, it's better to make this future-proof, in case the underlying
		// code changes
		e.logger.Warn("Authentication failed: could not obtain claims",
			zap.String("client_ip", clientIP),
			zap.Error(err),
		)
		return ctx, errFailedToObtainClaimsFromToken
	}

	if err = checkRequiredClaims(claims, pc.claimRules); err != nil {
		// The error names the claim but never its value.
		e.logger.Warn("Authentication failed: required claims not satisfied",
			zap.String("client_ip", clientIP),
			zap.String("issuer", unverifiedIssuer),
			zap.Error(err),
		)
		return ctx, errClaimNotAllowed
	}

	subject, err := getSubjectFromClaims(claims, pc.providerCfg.UsernameClaim, idToken.Subject)
	if err != nil {
		e.logger.Warn("Authentication failed: could not get subject from claims",
			zap.String("client_ip", clientIP),
			zap.Error(err),
		)
		return ctx, fmt.Errorf("failed to get subject from claims in the token: %w", err)
	}
	membership, err := getGroupsFromClaims(claims, pc.providerCfg.GroupsClaim)
	if err != nil {
		e.logger.Warn("Authentication failed: could not get groups from claims",
			zap.String("client_ip", clientIP),
			zap.String("subject", subject),
			zap.Error(err),
		)
		return ctx, fmt.Errorf("failed to get groups from claims in the token: %w", err)
	}

	cl := client.FromContext(ctx)
	cl.Auth = &authData{
		raw:        raw,
		claims:     claims,
		subject:    subject,
		membership: membership,
	}
	return client.NewContext(ctx, cl), nil
}

func (e *oidcExtension) resolveProvider(issuer string) (*providerContainer, error) {
	if len(e.providerContainers) == 1 {
		for _, pc := range e.providerContainers {
			return pc, nil
		}
	}
	pc, ok := e.providerContainers[issuer]
	if !ok {
		return nil, fmt.Errorf("no OIDC provider configured for the issuer %q", issuer)
	}
	return pc, nil
}

func (e *oidcExtension) processProviderConfig(ctx context.Context, p ProviderCfg) error {
	claimRules, compileErr := compileClaimRules(p.RequiredClaims)
	if compileErr != nil {
		return compileErr
	}
	pc := providerContainer{
		providerCfg: p,
		claimRules:  claimRules,
	}

	vCfg := &oidc.Config{
		ClientID:          p.Audience,
		SkipClientIDCheck: p.IgnoreAudience,
		SkipIssuerCheck:   p.IgnoreIssuer,
	}

	if p.PublicKeysFile != "" {
		pc.verifierCfg = vCfg
		if err := pc.refreshPublicKeysFile(); err != nil {
			return fmt.Errorf("failed to load JWKS file %q: %w", p.PublicKeysFile, err)
		}

		e.providerContainers[p.IssuerURL] = &pc

		return nil
	}

	httpTimeout := p.HTTPTimeout
	if httpTimeout == 0 {
		httpTimeout = defaultHTTPTimeout
	}

	pc.transport = &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   httpTimeout,
			KeepAlive: 10 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   httpTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}

	certPool, err := getIssuerCAPoolFromPath(p.IssuerCAPath)
	if err != nil {
		pc.transport.CloseIdleConnections()
		return err // the errors from this path have enough context already
	}

	if certPool != nil {
		pc.transport.TLSClientConfig = &tls.Config{
			RootCAs: certPool,
		}
	}

	pc.client = &http.Client{
		Timeout:   httpTimeout,
		Transport: pc.transport,
	}
	oidcContext := oidc.ClientContext(ctx, pc.client)
	if p.JWKSURL != "" {
		for _, alg := range allSupportedAlgorithms {
			vCfg.SupportedSigningAlgs = append(vCfg.SupportedSigningAlgs, string(alg))
		}
		keySet := newExpiringRemoteKeySet(oidcContext, p.JWKSURL)
		pc.verifier = oidc.NewVerifier(p.IssuerURL, keySet, vCfg)
		e.providerContainers[p.IssuerURL] = &pc
		return nil
	}

	pc.provider, err = oidc.NewProvider(oidcContext, p.IssuerURL)
	if err != nil {
		pc.transport.CloseIdleConnections()
		pc.client.CloseIdleConnections()
		return fmt.Errorf("failed to create OIDC provider for %q: %w", p.IssuerURL, err)
	}
	pc.verifier = pc.provider.Verifier(vCfg)

	e.providerContainers[p.IssuerURL] = &pc

	return nil
}

func getSubjectFromClaims(claims map[string]any, usernameClaim, fallback string) (string, error) {
	if usernameClaim != "" {
		username, found := claims[usernameClaim]
		if !found {
			return "", errClaimNotFound
		}

		sUsername, ok := username.(string)
		if !ok {
			return "", errUsernameNotString
		}

		return sUsername, nil
	}

	return fallback, nil
}

func getGroupsFromClaims(claims map[string]any, groupsClaim string) ([]string, error) {
	if groupsClaim != "" {
		var groups []string
		rawGroup, ok := claims[groupsClaim]
		if !ok {
			return nil, errGroupsClaimNotFound
		}
		switch v := rawGroup.(type) {
		case string:
			groups = append(groups, v)
		case []string:
			groups = v
		case []any:
			groups = make([]string, 0, len(v))
			for i := range v {
				groups = append(groups, fmt.Sprintf("%v", v[i]))
			}
		}

		return groups, nil
	}

	return []string{}, nil
}

func getIssuerCAPoolFromPath(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}

	rawCA, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("could not read the CA file %q: %w", path, err)
	}

	if len(rawCA) == 0 {
		return nil, fmt.Errorf("could not read the CA file %q: empty file", path)
	}

	// Unlike x509.CertPool.AppendCertsFromPEM, accept any PEM label and
	// headers, as earlier versions did for the first block of the file.
	// Blocks that do not hold a certificate are skipped.
	certPool := x509.NewCertPool()
	found := false
	var firstParseErr error
	for block, rest := pem.Decode(rawCA); block != nil; block, rest = pem.Decode(rest) {
		cert, parseErr := x509.ParseCertificate(block.Bytes)
		if parseErr != nil {
			if firstParseErr == nil {
				firstParseErr = parseErr
			}
			continue
		}
		certPool.AddCert(cert)
		found = true
	}
	if !found {
		if firstParseErr != nil {
			return nil, fmt.Errorf("cannot decode the contents of the CA file %q: no valid certificate found: %w", path, firstParseErr)
		}
		return nil, fmt.Errorf("cannot decode the contents of the CA file %q: no PEM-encoded certificate found", path)
	}

	return certPool, nil
}

func (e *oidcExtension) startFileWatchers(ctx context.Context) error {
	// Group provider containers by the parent directory of their
	// configured JWKS file. We react to any event in that directory
	// rather than matching the exact configured leaf path, because
	// projected-secret style rotations (notably Kubernetes) do not
	// rewrite the leaf file in place: they atomically swap a
	// "..data" symlink target, and the configured leaf path is a
	// symlink whose name never appears in any fsnotify event.
	dirsToWatch := make(map[string][]*providerContainer)

	for _, pc := range e.providerContainers {
		if pc.providerCfg.PublicKeysFile == "" {
			continue
		}

		absPath, err := filepath.Abs(pc.providerCfg.PublicKeysFile)
		if err != nil {
			return fmt.Errorf("failed to get absolute path for %q: %w", pc.providerCfg.PublicKeysFile, err)
		}

		dir := filepath.Dir(absPath)
		dirsToWatch[dir] = append(dirsToWatch[dir], pc)
	}

	if len(dirsToWatch) == 0 {
		return nil
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("failed to create file watcher: %w", err)
	}

	for dir := range dirsToWatch {
		if err := watcher.Add(dir); err != nil {
			watcher.Close()
			return fmt.Errorf("failed to watch directory %q: %w", dir, err)
		}
	}

	e.shutdownCH = make(chan struct{})
	go e.watchFiles(ctx, watcher, dirsToWatch)

	return nil
}

func (e *oidcExtension) watchFiles(ctx context.Context, watcher *fsnotify.Watcher, dirsToWatch map[string][]*providerContainer) {
	defer watcher.Close()

	for {
		select {
		case <-e.shutdownCH:
			return
		case <-ctx.Done():
			return
		case event, ok := <-watcher.Events:
			if !ok {
				return
			}

			if event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Remove|fsnotify.Chmod|fsnotify.Rename) == 0 {
				continue
			}

			absPath, err := filepath.Abs(event.Name)
			if err != nil {
				e.logger.Error("failed to get absolute path", zap.String("file", event.Name), zap.Error(err))
				continue
			}

			pcs, found := dirsToWatch[filepath.Dir(absPath)]
			if !found {
				continue
			}

			for _, pc := range pcs {
				if err := pc.refreshPublicKeysFile(); err != nil {
					e.logger.Error("failed to reload JWKS file", zap.String("file", pc.providerCfg.PublicKeysFile), zap.Error(err))
				}
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return
			}
			e.logger.Error("file watcher error", zap.Error(err))
		}
	}
}

// This struct is kept minimal to avoid unnecessary allocations, especially
// if the JWT is malicious and contains too many claims.
type idToken struct {
	Issuer string `json:"iss"`
}

// Get the issuer from the raw ID token.
// This function is unsafe because it does not verify the token's signature.
// It should only be used to determine which verifier to use for the token.
func getIssuerFromUnverifiedJWT(rawIDToken string) (string, error) {
	// TODO: it would be nice if we didn't have to parse the JWT here and then again in the verifier...
	jws, err := jose.ParseSignedCompact(rawIDToken, allSupportedAlgorithms)
	if err != nil {
		return "", fmt.Errorf("oidc: malformed jws: %w", err)
	}
	var token idToken
	if err := json.Unmarshal(jws.UnsafePayloadWithoutVerification(), &token); err != nil {
		return "", fmt.Errorf("oidc: failed to unmarshal claims: %w", err)
	}
	return token.Issuer, nil
}
