// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package xk8stest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSelectorFromMap(t *testing.T) {
	assert.Equal(t, "app=collector,tier=backend", SelectorFromMap(map[string]any{"app": "collector", "tier": "backend"}).String())
	assert.Empty(t, SelectorFromMap(nil).String())
	assert.PanicsWithValue(t, `label "replicas" must be a string, got int64`, func() {
		SelectorFromMap(map[string]any{"replicas": int64(2)})
	})
}
