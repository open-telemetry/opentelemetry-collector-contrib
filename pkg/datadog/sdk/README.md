# SDK listener

This package hosts SDK-facing HTTP routes for the Datadog extension. It provides endpoint discovery at `/info`, request deadlines, listener configuration and component lifecycle management. Routes can share one listener without depending on each other's backend implementations.

When RC is enabled, the listener serves `/v0.7/config` and forwards SDK instrumentation telemetry using Collector credentials.
