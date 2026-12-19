// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filterprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/filterprocessor"

import (
	"fmt"
	"strconv"
	"strings"

	"go.uber.org/zap"
)

// legacyConfigurationDocsURL is where the migration from the deprecated per-signal options is documented.
const legacyConfigurationDocsURL = "https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/main/processor/filterprocessor/README.md#legacy-configuration"

// warnDeprecatedConditions logs a single warning when any of the legacy
// per-signal OTTL condition options are configured. keys holds the deprecated
// option names that are in use, and replacement is the option to migrate to.
func warnDeprecatedConditions(logger *zap.Logger, replacement string, keys []string) {
	if len(keys) == 0 {
		return
	}
	quoted := make([]string, len(keys))
	for i, key := range keys {
		quoted[i] = strconv.Quote(key)
	}
	logger.Warn(
		fmt.Sprintf(
			"The %s filter processor option(s) are deprecated. They are still supported, but please migrate to %q. See %s for the migration path.",
			strings.Join(quoted, ", "),
			replacement,
			legacyConfigurationDocsURL,
		),
	)
}
