// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oauth2clientauthextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/oauth2clientauthextension"

import (
	"context"
	"fmt"
	"maps"
	"net/url"

	"github.com/golang-jwt/jwt/v5"
	"go.uber.org/multierr"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// parseSigningMethod returns the RSA signing method for the configured
// algorithm name, defaulting to RS256.
func parseSigningMethod(alg string) (*jwt.SigningMethodRSA, error) {
	switch alg {
	case jwt.SigningMethodRS256.Name, "":
		return jwt.SigningMethodRS256, nil
	case jwt.SigningMethodRS384.Name:
		return jwt.SigningMethodRS384, nil
	case jwt.SigningMethodRS512.Name:
		return jwt.SigningMethodRS512, nil
	default:
		return nil, fmt.Errorf("signature algorithm %q: %w", alg, errInvalidSignatureAlg)
	}
}

// jwtSigner signs JWTs with an RSA private key that is either configured
// inline or read from a file. When a file is configured, it is re-read on
// every signature so that rotated keys are picked up.
type jwtSigner struct {
	// key contains the contents of a PEM encoded RSA private key (PKCS#1 or PKCS#8).
	// PEM containers with a passphrase are not supported.
	key     []byte
	keyFile string
	keyID   string
	method  *jwt.SigningMethodRSA
	// privateClaims are merged into the claims of every signed JWT, overriding
	// any claims with the same name.
	privateClaims map[string]any
}

func newJWTSigner(cfg *Config) (*jwtSigner, error) {
	method, err := parseSigningMethod(cfg.SignatureAlgorithm)
	if err != nil {
		return nil, err
	}
	s := &jwtSigner{
		key:           []byte(cfg.ClientCertificateKey),
		keyFile:       cfg.ClientCertificateKeyFile,
		keyID:         cfg.ClientCertificateKeyID,
		method:        method,
		privateClaims: cfg.Claims,
	}
	// Load the key once up front so that misconfiguration is reported early.
	if _, err := s.loadKey(); err != nil {
		return nil, multierr.Combine(errNoClientCertificateProvided, err)
	}
	return s, nil
}

func (s *jwtSigner) loadKey() ([]byte, error) {
	if s.keyFile == "" {
		return s.key, nil
	}
	key, err := readCredentialsFile(s.keyFile)
	if err != nil {
		return nil, err
	}
	return []byte(key), nil
}

// sign merges the private claims into claims and returns the signed JWT.
// typ sets the JWT "typ" header; when empty, the default "JWT" is used.
func (s *jwtSigner) sign(claims jwt.MapClaims, typ string) (string, error) {
	keyPEM, err := s.loadKey()
	if err != nil {
		return "", err
	}
	pk, err := jwt.ParseRSAPrivateKeyFromPEM(keyPEM)
	if err != nil {
		return "", err
	}

	maps.Copy(claims, s.privateClaims)

	token := jwt.NewWithClaims(s.method, claims)
	if s.keyID != "" {
		token.Header["kid"] = s.keyID
	}
	if typ != "" {
		token.Header["typ"] = typ
	}
	return token.SignedString(pk)
}

// postTokenRequest sends a token request with x/oauth2's client credentials
// implementation, so the response is parsed the same way as with a client
// secret. params holds the fields for the grant or client authentication
// method, and may override grant_type. No client secret is sent, and
// client_id is only sent when it is not empty. endpointParams are merged into
// params; they may override grant_type but no other parameter set by the
// extension.
func postTokenRequest(ctx context.Context, tokenURL, clientID string, scopes []string, params, endpointParams url.Values) (*oauth2.Token, error) {
	v := maps.Clone(params)
	for k, p := range endpointParams {
		// Allow grant_type to be overridden to allow interoperability with
		// non-compliant implementations.
		_, set := v[k]
		if (set && k != "grant_type") || (k == "client_id" && clientID != "") {
			return nil, fmt.Errorf("oauth2: cannot overwrite parameter %q", k)
		}
		v[k] = p
	}

	conf := &clientcredentials.Config{
		ClientID:       clientID,
		TokenURL:       tokenURL,
		Scopes:         scopes,
		EndpointParams: v,
		AuthStyle:      oauth2.AuthStyleInParams,
	}
	return conf.Token(ctx)
}
