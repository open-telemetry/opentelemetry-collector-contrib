# Remote Configuration adapter

This module serves the [Datadog SDK Remote Configuration protocol](https://docs.datadoghq.com/remote_configuration/) through the Datadog extension. It reuses the published Agent RC service for backend polling, signature verification, caching and targeting. A separate Datadog Agent process is not required.

The adapter registers `POST /v0.7/config` on the shared SDK listener. SDKs discover the endpoint through `GET /info` and use their existing Agent RC clients. See the [extension configuration](../../../extension/datadogextension/README.md#sdk-remote-configuration-experimental).

## Identity and targeting

Builds must explicitly set the Agent compatibility version with `-X github.com/DataDog/datadog-agent/pkg/version.AgentVersion=<compatible-version>`. RC rejects placeholder versions, including the dependency's `6.0.0` default. The same version is reported to the backend and at `/info`; it is not the Collector release version. The final Collector identity contract remains open.

RC uses the extension's resolved hostname. Service, environment and version targeting are supported. Per-SDK container-tag enrichment is not provided.

## Transport limitations

The published engine owns its backend HTTP client. Basic proxy settings are inherited from the extension, but custom CA/mTLS settings, headers and HTTP instrumentation are not. TLS verification is required.

`request_timeout` limits SDK-facing requests. The outer listener timeout leaves one additional second for a deadline response. These limits do not cancel the engine's background requests or guarantee bounded shutdown; backend deadlines and connection cleanup need further work.
