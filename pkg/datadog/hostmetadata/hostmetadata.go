// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package hostmetadata // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/hostmetadata"

import (
	"time"

	"github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes/source"
	"go.opentelemetry.io/collector/component"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/hostmetadata"
)

// GetSourceProvider returns a provider which can be used to identify a source
func GetSourceProvider(set component.TelemetrySettings, configHostname string, timeout time.Duration) (source.Provider, error) {
	return hostmetadata.GetSourceProvider(set, configHostname, timeout)
}

// GetSourceProviderWithDetectors returns a provider which can be used to identify a source,
// using only the given hostname detectors in the given priority order.
// If detectors is nil, all detectors are used in the default order. An empty (non-nil) list is an error.
func GetSourceProviderWithDetectors(set component.TelemetrySettings, configHostname string, timeout time.Duration, detectors []string) (source.Provider, error) {
	return hostmetadata.GetSourceProviderWithDetectors(set, configHostname, timeout, detectors)
}
