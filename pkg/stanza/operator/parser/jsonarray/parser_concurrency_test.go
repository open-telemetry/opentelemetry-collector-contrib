// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package jsonarray

import (
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/valyala/fastjson"
)

func TestParseFuncsConcurrent(t *testing.T) {
	toArray := generateParseToArrayFunc(new(fastjson.ParserPool))
	toMap := generateParseToMapFunc(new(fastjson.ParserPool), []string{"a", "n", "b"})

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 2000 {
				s := fmt.Sprintf("g%d-i%d-padding-padding", g, i)
				line := fmt.Sprintf(`[%q, %d, %q]`, s, i, s)

				got, err := toArray(line)
				if !assert.NoError(t, err) || !assert.Equal(t, []any{s, int64(i), s}, got) {
					return
				}
				got, err = toMap(line)
				if !assert.NoError(t, err) || !assert.Equal(t, map[string]any{"a": s, "n": int64(i), "b": s}, got) {
					return
				}
			}
		})
	}
	wg.Wait()
}
