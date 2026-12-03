# SDK listener

This module hosts SDK-facing HTTP routes for the Datadog extension. It provides endpoint discovery at `/info`, request deadlines, listener configuration and component lifecycle management. Routes can share one listener without depending on each other's backend implementations.

The RC adapter registers `POST /v0.7/config`. No trace, log, metric, DI or instrumentation telemetry forwarding routes are provided by this change.
