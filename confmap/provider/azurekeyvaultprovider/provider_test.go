// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azurekeyvaultprovider

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"
)

type testKeyVaultClient struct {
	secretValue string
	err         error
}

func (c *testKeyVaultClient) GetSecret(_ context.Context, _, _ string, _ *azsecrets.GetSecretOptions) (azsecrets.GetSecretResponse, error) {
	if c.err != nil {
		return azsecrets.GetSecretResponse{}, c.err
	}
	val := c.secretValue
	return azsecrets.GetSecretResponse{
		Secret: azsecrets.Secret{Value: &val},
	}, nil
}

const mockVaultURI = "https://mock-vault.vault.azure.net"

func newTestProvider(secretValue string) confmap.Provider {
	return &provider{
		client:   &testKeyVaultClient{secretValue: secretValue},
		vaultURI: mockVaultURI,
		logger:   zap.NewNop(),
	}
}

func newTestProviderWithError(err error) confmap.Provider {
	return &provider{
		client:   &testKeyVaultClient{err: err},
		vaultURI: mockVaultURI,
		logger:   zap.NewNop(),
	}
}

func TestFetchSecretInlineVaultURL(t *testing.T) {
	secretValue := "my-value"

	p := newTestProvider(secretValue)
	result, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/my-secret", nil)

	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, secretValue, value)
}

func TestFetchSecretEnvVarVaultURI(t *testing.T) {
	t.Setenv(vaultURIEnvVar, mockVaultURI)
	secretValue := "my-value"

	p := newTestProvider(secretValue)
	result, err := p.Retrieve(t.Context(), "azurekeyvault:my-secret", nil)

	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, secretValue, value)
}

func TestMissingVaultURI(t *testing.T) {
	p := newTestProvider("value")
	_, err := p.Retrieve(t.Context(), "azurekeyvault:my-secret", nil)

	assert.ErrorContains(t, err, vaultURIEnvVar)
}

func TestFetchSecretInlineVaultURLWithJSONKey(t *testing.T) {
	secretValue := "my-value"
	secretJSON := fmt.Sprintf(`{"password": %q}`, secretValue)

	p := newTestProvider(secretJSON)
	result, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/my-secret#password", nil)

	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, secretValue, value)
}

func TestInlineVaultURLMissingSecretName(t *testing.T) {
	p := newTestProvider("value")
	_, err := p.Retrieve(t.Context(), "azurekeyvault:https://myvault.vault.azure.net", nil)

	assert.Error(t, err)
}

func TestFetchSecretIgnoresDefault(t *testing.T) {
	secretName := "my-secret"
	secretValue := "my-value"

	p := newTestProvider(secretValue)
	result, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/"+secretName+":-defaultValue", nil)

	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, secretValue, value)
}

func TestFetchSecretJSONKey(t *testing.T) {
	secretName := "my-secret"
	secretValue := "my-value"
	secretJSON := fmt.Sprintf(`{"field1": %q}`, secretValue)

	p := newTestProvider(secretJSON)
	result, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/"+secretName+"#field1", nil)

	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, secretValue, value)
}

func TestFetchSecretJSONKeyInvalidJSON(t *testing.T) {
	p := newTestProvider("not-json")
	_, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/my-secret#field1", nil)

	assert.ErrorContains(t, err, "unmarshalling")
	assert.NoError(t, p.Shutdown(t.Context()))
}

func TestFetchSecretJSONKeyMissing(t *testing.T) {
	secretJSON := `{"other-field": "value"}`

	p := newTestProvider(secretJSON)
	_, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/my-secret#field1", nil)

	assert.ErrorContains(t, err, "field \"field1\" not found")
	assert.NoError(t, p.Shutdown(t.Context()))
}

func TestFetchSecretJSONKeyMissingWithDefault(t *testing.T) {
	secretJSON := `{"other-field": "value"}`
	defaultValue := "fallback"

	p := newTestProvider(secretJSON)
	result, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/my-secret#field1:-"+defaultValue, nil)

	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, defaultValue, value)
}

func TestDefaultValueEmptySelector(t *testing.T) {
	defaultValue := "fallback"

	p := newTestProvider("anything")
	result, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/:-"+defaultValue, nil)

	require.NoError(t, err)
	assert.NoError(t, p.Shutdown(t.Context()))

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, defaultValue, value)
}

func TestUnsupportedScheme(t *testing.T) {
	p := newTestProvider("value")
	_, err := p.Retrieve(t.Context(), "file:/some/path", nil)

	assert.Error(t, err)
}

func TestClientError(t *testing.T) {
	p := newTestProviderWithError(fmt.Errorf("vault unreachable"))
	_, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/my-secret", nil)

	assert.Error(t, err)
}

func TestSecretNotFoundFallbackToDefault(t *testing.T) {
	notFoundErr := &azcore.ResponseError{StatusCode: http.StatusNotFound}
	p := newTestProviderWithError(notFoundErr)

	result, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/missing-secret:-fallback", nil)

	require.NoError(t, err)
	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, "fallback", value)
}

func TestSecretNotFoundNoDefaultReturnsError(t *testing.T) {
	notFoundErr := &azcore.ResponseError{StatusCode: http.StatusNotFound}
	p := newTestProviderWithError(notFoundErr)

	_, err := p.Retrieve(t.Context(), "azurekeyvault:"+mockVaultURI+"/missing-secret", nil)

	assert.ErrorContains(t, err, "missing-secret")
}

func TestScheme(t *testing.T) {
	p := NewFactory().Create(confmap.ProviderSettings{})
	assert.Equal(t, "azurekeyvault", p.Scheme())
}

func TestFactory(t *testing.T) {
	p := NewFactory().Create(confmap.ProviderSettings{})
	_, ok := p.(*provider)
	require.True(t, ok)
}
