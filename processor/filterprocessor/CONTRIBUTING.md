# Contributing

This guide is specific to the filter processor.  All guidelines in [Collector Contrib's CONTRIBUTING.MD](https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/CONTRIBUTING.md) must also be followed.

## New Functions

If a new function is not specific to the filter processor it should be added to the [OpenTelemetry Transformation Language](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/pkg/ottl) instead.

New functions must be added to the appropriate default functions map in `functions.go`.

New functions must start as experimental by wrapping their factory with `newExperimentalFactory` when adding it to the map, and must be listed under "Experimental functions" in the README.  See [Function stability](README.md#function-stability) for how experimental functions are promoted.

Unit tests must be added for all new functions.
