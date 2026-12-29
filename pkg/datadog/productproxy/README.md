# SDK product forwarding

This package registers Datadog SDK product routes on the shared [SDK listener](../sdk/README.md) and forwards matching requests to `<intake>.<site>` with Agent-equivalent headers. It is configured through the `products` block of the [Datadog extension](../../../extension/datadogextension/README.md#sdk-product-forwarding-experimental).

Forwarding policy:

- Destinations are fixed per route. EVP requests must name an allowed `X-Datadog-EVP-Subdomain` and path; anything else is rejected with 403.
- SDK-supplied `DD-API-KEY`, `DD-APPLICATION-KEY`, `Authorization`, `Cookie` and `X-Forwarded-*` headers are removed. The Collector's API key is injected (as a bearer token for Data Jobs Monitoring).
- Debugger and SymDB uploads keep the SDK's `ddtags` query and append `host`, `default_env` and configured tags.
- The listener decompresses request bodies, so payloads are forwarded uncompressed.
- Intake status codes are returned to the SDK; profiling `202 Accepted` is reported as `200 OK`. Network failures return 502 and timeouts 504.
