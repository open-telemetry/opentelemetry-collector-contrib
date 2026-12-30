// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package jsonarray

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	commontestutil "github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/internal/metadata"
)

func TestParseFuncsConcurrent(t *testing.T) {
	defer commontestutil.SetFeatureGateForTest(t, metadata.LogsJSONParserArrayFeatureGate, true)()

	set := componenttest.NewNopTelemetrySettings()

	arrayOp, err := NewConfigWithID("array").Build(set)
	require.NoError(t, err)
	toArray := arrayOp.(*Parser).parse

	mapCfg := NewConfigWithID("map")
	mapCfg.Header = "a,n,b,obj"
	mapOp, err := mapCfg.Build(set)
	require.NoError(t, err)
	toMap := mapOp.(*Parser).parse

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 2000 {
				s := fmt.Sprintf("g%d-i%d-padding-padding", g, i)
				obj := fmt.Sprintf(`{"k":%q}`, s)
				line := fmt.Sprintf(`[%q, %d, %q, %s]`, s, i, s, obj)

				got, parseErr := toArray(line)
				if !assert.NoError(t, parseErr) || !assert.Equal(t, []any{s, int64(i), s, obj}, got) {
					return
				}

				got, parseErr = toMap(line)
				if !assert.NoError(t, parseErr) || !assert.Equal(t, map[string]any{"a": s, "n": int64(i), "b": s, "obj": obj}, got) {
					return
				}

				if i%200 == 0 {
					_, parseErr = toArray("[invalid")
					assert.ErrorContains(t, parseErr, "failed to parse entry")
					_, parseErr = toMap("[invalid")
					assert.ErrorContains(t, parseErr, "failed to parse entry")
					_, parseErr = toMap(`["only-one"]`)
					assert.ErrorContains(t, parseErr, "wrong number of fields")
				}
			}
		})
	}
	wg.Wait()
}
