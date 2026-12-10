// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package spanprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func TestSpanProcessor_ToAttributesOptionalGroupNotMatched(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.Rename.ToAttributes = &ToAttributes{
		Rules: []string{`^/api/(?P<version>v\d+/)?users/(?P<userId>\d+)$`},
	}
	sp, err := newSpanProcessor(*cfg)
	require.NoError(t, err)

	span := ptrace.NewSpan()
	span.SetName("/api/users/123")
	require.NotPanics(t, func() { sp.processToAttributes(span) })

	assert.Equal(t, "/api/users/{userId}", span.Name())
	assert.Equal(t, map[string]any{"userId": "123"}, span.Attributes().AsRaw())
}
