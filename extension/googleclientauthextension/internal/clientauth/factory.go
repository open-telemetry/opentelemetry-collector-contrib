// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clientauth // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/googleclientauthextension/internal/clientauth"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"cloud.google.com/go/auth/credentials/idtoken"
	"cloud.google.com/go/auth/oauth2adapt"
	"cloud.google.com/go/compute/metadata"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
	"golang.org/x/oauth2"
	"google.golang.org/grpc/credentials/oauth"
)

const (
	// Choose a well-known environment variable for allowing project ID
	// override.
	// This environment variable is also used by Google Auth library for Go
	// (https://pkg.go.dev/cloud.google.com/go/auth) in project ID detection
	// process.
	envProjectID = "GOOGLE_CLOUD_PROJECT"

	// envUniverseDomain is the standard Google Cloud environment variable for
	// specifying the universe domain when not explicitly set in config.
	envUniverseDomain = "GOOGLE_CLOUD_UNIVERSE_DOMAIN"
)

func CreateExtension(_ context.Context, _ extension.Settings, cfg component.Config) (extension.Extension, error) {
	config := cfg.(*Config)
	ca := &clientAuthenticator{
		config:                config,
		newIDTokenCredentials: idtoken.NewCredentials,
		getDefaultEmail:       defaultServiceAccountEmail,
	}
	return ca, nil
}

// clientAuthenticator supplies credentials from an oauth.TokenSource.
type clientAuthenticator struct {
	*oauth.TokenSource
	config *Config

	// principal is the subject of google_managed_kafka tokens, resolved on Start.
	principal string

	newIDTokenCredentials func(opts *idtoken.Options) (*auth.Credentials, error)
	getDefaultEmail       func(ctx context.Context) (string, error)
}

func (ca *clientAuthenticator) Start(ctx context.Context, _ component.Host) error {
	config := ca.config
	universeDomain := config.UniverseDomain
	if universeDomain == "" {
		universeDomain = os.Getenv(envUniverseDomain)
	}
	if err := validateUniverseDomain(universeDomain); err != nil {
		return err
	}
	creds, err := credentials.DetectDefault(&credentials.DetectOptions{
		Scopes: config.Scopes,
	})
	if err != nil {
		return err
	}
	err = validateCredentialsUniverseDomain(ctx, creds, universeDomain)
	if err != nil {
		return err
	}
	config.UniverseDomain = universeDomain
	// Allow users to override the Project ID using environment variables
	if config.Project == "" {
		config.Project = os.Getenv(envProjectID)
	}
	if config.Project == "" {
		if config.Project, err = creds.ProjectID(ctx); err != nil {
			return fmt.Errorf("failed to get project from application default credentials: %w", err)
		}
	}
	if config.Project == "" {
		return errors.New("no project set in config or found with application default credentials")
	}
	if config.QuotaProject == "" {
		if config.QuotaProject, err = creds.QuotaProjectID(ctx); err != nil {
			return fmt.Errorf("failed to get quota project from application default credentials: %w", err)
		}
	}
	if config.TokenType == googleManagedKafka {
		ca.principal, err = ca.resolvePrincipal(ctx, creds)
		if err != nil {
			return err
		}
	}
	source, err := ca.newTokenSource(creds)
	if err != nil {
		return err
	}
	ca.TokenSource = &oauth.TokenSource{TokenSource: source}
	return nil
}

func validateCredentialsUniverseDomain(ctx context.Context, creds *auth.Credentials, configured string) error {
	// Match cloud.google.com/go/auth transport semantics: for file-based credentials
	// (non-empty JSON), always validate against the configured universe domain (or
	// the default "googleapis.com"). For compute metadata credentials (empty JSON),
	// validate only when a universe domain was explicitly configured via config or
	// GOOGLE_CLOUD_UNIVERSE_DOMAIN so existing GCE/GKE deployments without an explicit
	// universe_domain continue to work seamlessly across universes.
	if len(creds.JSON()) == 0 && configured == "" {
		return nil
	}
	expected := configured
	if expected == "" {
		expected = defaultUniverseDomain
	}
	actual, err := creds.UniverseDomain(ctx)
	if err != nil {
		return fmt.Errorf("failed to get universe domain from application default credentials: %w", err)
	}
	actual = strings.TrimSpace(actual)
	if actual == "" {
		actual = defaultUniverseDomain
	}
	if actual != expected {
		return fmt.Errorf(
			"the configured universe domain (%q) does not match the universe domain found in the credentials (%q). If you haven't configured the universe domain explicitly, %q is the default",
			expected,
			actual,
			defaultUniverseDomain,
		)
	}
	return nil
}

// resolvePrincipal returns the principal from the config, else the client_email of a service
// account key, else the default service account email from the metadata server.
func (ca *clientAuthenticator) resolvePrincipal(ctx context.Context, creds *auth.Credentials) (string, error) {
	if ca.config.Principal != "" {
		return ca.config.Principal, nil
	}
	credsJSON := creds.JSON()
	if len(credsJSON) == 0 {
		email, err := ca.getDefaultEmail(ctx)
		if err != nil {
			return "", fmt.Errorf("failed to get the default service account email from the metadata server, set principal in the config: %w", err)
		}
		return email, nil
	}
	var v struct {
		ClientEmail string `json:"client_email"`
	}
	if err := json.Unmarshal(credsJSON, &v); err == nil && v.ClientEmail != "" {
		return v.ClientEmail, nil
	}
	return "", errors.New("no principal found in application default credentials, set principal in the config")
}

func defaultServiceAccountEmail(ctx context.Context) (string, error) {
	return metadata.EmailWithContext(ctx, "default")
}

func (ca *clientAuthenticator) newTokenSource(creds *auth.Credentials) (oauth2.TokenSource, error) {
	if ca.config.TokenType == idToken {
		var err error
		creds, err = ca.newIDTokenCredentials(&idtoken.Options{
			Audience: ca.config.Audience,
			// Reuse the credentials file selected by ADC so ID tokens use the
			// same identity; otherwise idtoken skips the gcloud well-known file
			// and falls back to the metadata server on GCE.
			CredentialsJSON: creds.JSON(), //nolint:staticcheck // SA1019: JSON was already loaded by ADC (DetectDefault), not from an untrusted source.
		})
		if err != nil {
			return nil, err
		}
	}
	return oauth2adapt.TokenSourceFromTokenProvider(creds), nil
}

func (*clientAuthenticator) Shutdown(_ context.Context) error {
	return nil
}
