// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package xfilterprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor/xfilterprocessor"

import (
	"maps"
	"slices"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter/filterottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile/ottlprofile"
)

// DefaultProfileFunctions returns the default OTTL functions available in the profile context.
func DefaultProfileFunctions() []ottl.Factory[*ottlprofile.TransformContext] {
	return slices.Collect(maps.Values(filterottl.StandardProfileFuncs()))
}
