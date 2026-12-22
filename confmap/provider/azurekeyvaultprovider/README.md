# Azure Key Vault Config Provider

| Status                   |           |
| ------------------------ | --------- |
| Stability                | [alpha]   |
| Distributions            | [contrib] |

Retrieves configuration values from [Azure Key Vault](https://learn.microsoft.com/en-us/azure/key-vault/secrets/about-secrets).

## Scheme

`azurekeyvault`

## Syntax

```
${azurekeyvault:SECRET_NAME}
${azurekeyvault:SECRET_NAME#JSON_KEY}
${azurekeyvault:SECRET_NAME:-default_value}
${azurekeyvault:SECRET_NAME#JSON_KEY:-default_value}
```

## Configuration

Set the `AZURE_KEYVAULT_URI` environment variable to your vault endpoint before starting the collector:

```sh
export AZURE_KEYVAULT_URI=https://my-vault.vault.azure.net/
```

Authentication is handled automatically by [`DefaultAzureCredential`](https://learn.microsoft.com/en-us/azure/developer/go/azure-sdk-authentication), which tries the following in order:

1. Environment variables (`AZURE_CLIENT_ID`, `AZURE_CLIENT_SECRET`, `AZURE_TENANT_ID`)
2. Workload identity (Kubernetes)
3. Managed identity (Azure VMs, Azure Container Instances, etc.)
4. Azure CLI (`az login`)

## Usage

### Plain secret

Store the secret value directly in Azure Key Vault and reference it by name:

```yaml
receivers:
  sqlserver:
    datasource: "server=myserver.database.windows.net;user id=${azurekeyvault:sql-username};password=${azurekeyvault:sql-password}"
```

### JSON secret (multiple fields from one secret)

Store a JSON object as the secret value in Azure Key Vault:

```json
{"username": "myuser", "password": "mypassword"}
```

Then extract individual fields using `#`:

```yaml
receivers:
  sqlserver:
    datasource: "server=myserver.database.windows.net;user id=${azurekeyvault:mssql-credentials#username};password=${azurekeyvault:mssql-credentials#password}"
```

### Default value

Provide a fallback value using `:-`:

```yaml
receivers:
  sqlserver:
    datasource: "server=myserver;password=${azurekeyvault:sql-password:-fallback}"
```

[alpha]: https://github.com/open-telemetry/opentelemetry-collector#alpha
[contrib]: https://github.com/open-telemetry/opentelemetry-collector-releases/tree/main/distributions/otelcol-contrib
