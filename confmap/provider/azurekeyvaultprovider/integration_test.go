//go:build integration

package azurekeyvaultprovider

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
	"go.uber.org/zap"
)

const (
	testVaultURI         = "https://gdivya-test-kv.vault.azure.net/"
	testPlainSecret      = "nrdot-test-password"
	testPlainSecretValue = "sqlserver"
	testJSONSecret       = "nrdot-mssql-creds"
	testJSONSecretValue  = `{"username":"sqlserver","password":"sqlserver"}`
)

// setupSecrets creates the test secrets in Key Vault before running tests.
func setupSecrets(t *testing.T) {
	t.Helper()
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	require.NoError(t, err, "failed to create Azure credential")

	client, err := azsecrets.NewClient(testVaultURI, cred, nil)
	require.NoError(t, err, "failed to create Key Vault client")

	ctx := context.Background()

	plainVal := testPlainSecretValue
	_, err = client.SetSecret(ctx, testPlainSecret, azsecrets.SetSecretParameters{Value: &plainVal}, nil)
	require.NoError(t, err, "failed to create plain secret")
	t.Logf("created secret: %s", testPlainSecret)

	jsonVal := testJSONSecretValue
	_, err = client.SetSecret(ctx, testJSONSecret, azsecrets.SetSecretParameters{Value: &jsonVal}, nil)
	require.NoError(t, err, "failed to create JSON secret")
	t.Logf("created secret: %s", testJSONSecret)
}

func newIntegrationProvider(t *testing.T) confmap.Provider {
	t.Helper()
	logger, _ := zap.NewDevelopment()
	return NewFactory().Create(confmap.ProviderSettings{Logger: logger})
}

// inlineURI builds a URI with the vault URL embedded inline — no env var needed.
func inlineURI(secret string) string {
	return fmt.Sprintf("azurekeyvault:%s/%s", testVaultURI, secret)
}

func TestIntegration_PlainSecret(t *testing.T) {
	setupSecrets(t)
	p := newIntegrationProvider(t)

	result, err := p.Retrieve(context.Background(), inlineURI(testPlainSecret), nil)
	require.NoError(t, err)

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, testPlainSecretValue, value)
	t.Logf("plain secret value: %s", value)
}

func TestIntegration_JSONKeyExtraction_Username(t *testing.T) {
	setupSecrets(t)
	p := newIntegrationProvider(t)

	result, err := p.Retrieve(context.Background(), inlineURI(testJSONSecret)+"#username", nil)
	require.NoError(t, err)

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, "sqlserver", value)
	t.Logf("username: %s", value)
}

func TestIntegration_JSONKeyExtraction_Password(t *testing.T) {
	setupSecrets(t)
	p := newIntegrationProvider(t)

	result, err := p.Retrieve(context.Background(), inlineURI(testJSONSecret)+"#password", nil)
	require.NoError(t, err)

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, testPlainSecretValue, value)
	t.Logf("password: %s", value)
}

func TestIntegration_DefaultValue_SecretNotFound(t *testing.T) {
	p := newIntegrationProvider(t)

	result, err := p.Retrieve(context.Background(), inlineURI("nonexistent-secret")+":-fallback-value", nil)
	require.NoError(t, err)

	value, err := result.AsRaw()
	require.NoError(t, err)
	assert.Equal(t, "fallback-value", value)
}

func TestIntegration_MissingVaultURI(t *testing.T) {
	os.Unsetenv(vaultURIEnvVar)
	logger, _ := zap.NewDevelopment()
	p := NewFactory().Create(confmap.ProviderSettings{Logger: logger})

	_, err := p.Retrieve(context.Background(), "azurekeyvault:some-secret", nil)
	assert.ErrorContains(t, err, vaultURIEnvVar)
}
