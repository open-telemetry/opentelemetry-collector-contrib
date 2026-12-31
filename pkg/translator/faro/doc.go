// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:generate make mdatagen

package faro // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/faro"

import (
	// Keeps the stable feature gates registered until their removal.
	_ "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/faro/internal/metadata"
)
