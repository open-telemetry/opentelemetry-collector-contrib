// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheus // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus"

import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus/internal/metadata"

// KeepIdentifyingResourceAttributesGate controls whether identifying service resource
// attributes are preserved as labels on target_info in addition to job and instance.
var KeepIdentifyingResourceAttributesGate = metadata.PkgPrometheusKeepIdentifyingResourceAttributesFeatureGate
