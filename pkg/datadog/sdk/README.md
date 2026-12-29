# SDK listener

This package hosts SDK-facing HTTP routes for the Datadog extension. It provides endpoint discovery at `/info`, request deadlines, listener configuration and component lifecycle management. Routes can share one listener without depending on each other's backend implementations.

When RC is enabled, the listener serves `/v0.7/config` and forwards SDK instrumentation telemetry using Collector credentials. The [product forwarder](../productproxy/README.md) registers profiling, Data Streams, Data Jobs, EVP and Live Debugging routes. Traces, metrics and logs are not accepted here; SDKs send them through OTLP.

Routes match exactly unless `Prefix` is set, in which case the longest matching prefix wins and the path must end with `/`. Query parameters are rejected unless the route sets `AllowQuery`.
