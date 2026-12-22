// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:generate make mdatagen

package azurekeyvaultprovider // import "github.com/open-telemetry/opentelemetry-collector-contrib/confmap/provider/azurekeyvaultprovider"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"
)

const (
	schemeName     = "azurekeyvault"
	vaultURIEnvVar = "AZURE_KEYVAULT_URI"
)

type keyVaultClient interface {
	GetSecret(ctx context.Context, name, version string, options *azsecrets.GetSecretOptions) (azsecrets.GetSecretResponse, error)
}

type provider struct {
	client   keyVaultClient
	vaultURI string
	logger   *zap.Logger
}

// NewFactory returns a new confmap.ProviderFactory that creates a confmap.Provider
// which reads configuration from Azure Key Vault.
//
// This Provider supports the "azurekeyvault" scheme and can be called with a selector:
//
//	`azurekeyvault:SECRET_NAME`
//
// The vault URI is read from the AZURE_KEYVAULT_URI environment variable.
// Authentication uses DefaultAzureCredential, which supports managed identity,
// environment variables, and Azure CLI credentials automatically.
//
// A specific JSON field can be extracted using the # suffix:
//
//	`azurekeyvault:SECRET_NAME#json_key`
//
// A default value can be provided using the :- suffix:
//
//	`azurekeyvault:SECRET_NAME:-default_value`
func NewFactory() confmap.ProviderFactory {
	return confmap.NewProviderFactory(newWithSettings)
}

func newWithSettings(ps confmap.ProviderSettings) confmap.Provider {
	return &provider{logger: ps.Logger}
}

func (p *provider) Retrieve(ctx context.Context, uri string, _ confmap.WatcherFunc) (*confmap.Retrieved, error) {
	if !strings.HasPrefix(uri, schemeName+":") {
		return nil, fmt.Errorf("%q uri is not supported by %q provider", uri, schemeName)
	}

	spec := strings.TrimPrefix(uri, schemeName+":")
	// split by :- to get the default value
	selector, defaultValue, hasDefaultValue := strings.Cut(spec, ":-")
	// split by # to get the json key
	selector, secretJSONKey, jsonKeyFound := strings.Cut(selector, "#")

	// Resolve vault URI — inline URL takes priority over env var.
	// Inline syntax: azurekeyvault:https://myvault.vault.azure.net/secret-name
	var vaultURI, secretName string
	if strings.HasPrefix(selector, "https://") {
		// Extract vault base URL (up to the 3rd slash) and secret name after it.
		// e.g. https://myvault.vault.azure.net/my-secret
		withoutScheme := strings.TrimPrefix(selector, "https://")
		slashIdx := strings.Index(withoutScheme, "/")
		if slashIdx == -1 {
			return nil, fmt.Errorf("inline vault URI %q must include a secret name after the host", selector)
		}
		vaultURI = "https://" + withoutScheme[:slashIdx]
		secretName = withoutScheme[slashIdx+1:]
	} else {
		vaultURI = os.Getenv(vaultURIEnvVar)
		if vaultURI == "" {
			return nil, fmt.Errorf("vault URI must be set via %q env var or inline in the URI (azurekeyvault:https://myvault.vault.azure.net/secret-name)", vaultURIEnvVar)
		}
		secretName = selector
	}

	if p.client == nil || p.vaultURI != vaultURI {
		cred, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create Azure credential: %w", err)
		}
		client, err := azsecrets.NewClient(vaultURI, cred, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to create Azure Key Vault client: %w", err)
		}
		p.client = client
		p.vaultURI = vaultURI
	}

	if secretName == "" && hasDefaultValue {
		p.logger.Warn("azure key vault selector empty, falling back to default value")
		return confmap.NewRetrieved(defaultValue)
	}

	response, err := p.client.GetSecret(ctx, secretName, "", nil)
	if err != nil {
		var respErr *azcore.ResponseError
		if hasDefaultValue && errors.As(err, &respErr) && respErr.StatusCode == http.StatusNotFound {
			p.logger.Warn("secret not found in Azure Key Vault, falling back to default value", zap.String("secret", secretName))
			return confmap.NewRetrieved(defaultValue)
		}
		return nil, fmt.Errorf("error getting secret %q from Azure Key Vault: %w", secretName, err)
	}

	if response.Value == nil {
		return nil, fmt.Errorf("secret %q has no value", secretName)
	}

	secretValue := *response.Value

	if jsonKeyFound {
		var secretFieldsMap map[string]any
		if err := json.Unmarshal([]byte(secretValue), &secretFieldsMap); err != nil {
			return nil, fmt.Errorf("error unmarshalling secret %q as JSON: %w", secretName, err)
		}
		fieldValue, ok := secretFieldsMap[secretJSONKey]
		if !ok {
			if hasDefaultValue {
				p.logger.Warn("field not found in secret map, falling back to default value")
				return confmap.NewRetrieved(defaultValue)
			}
			return nil, fmt.Errorf("field %q not found in secret %q", secretJSONKey, secretName)
		}
		return confmap.NewRetrieved(fieldValue)
	}

	return confmap.NewRetrieved(secretValue)
}

func (*provider) Scheme() string {
	return schemeName
}

func (*provider) Shutdown(context.Context) error {
	return nil
}
