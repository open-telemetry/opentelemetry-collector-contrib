// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter

import (
	"math/rand/v2"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"
)

func referenceSanitizeDataStreamField(field, disallowed, appendSuffix string) string {
	field = strings.Map(func(r rune) rune {
		if strings.ContainsRune(disallowed, r) {
			return '_'
		}
		return unicode.ToLower(r)
	}, field)
	if len(field) > maxDataStreamBytes-len(appendSuffix) {
		field = field[:maxDataStreamBytes-len(appendSuffix)]
	}
	return field + appendSuffix
}

func TestSanitizeDataStreamFieldMatchesReference(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	alphabet := []rune("abcxyzABCXYZ0189._-\\/*?\"<>| ,#:\u00e9\u00c9\u2028")
	for range 50000 {
		n := r.IntN(130)
		b := make([]rune, n)
		for i := range b {
			b[i] = alphabet[r.IntN(len(alphabet))]
		}
		in := string(b)
		for _, disallowed := range []string{disallowedDatasetRunes, disallowedNamespaceRunes, disallowedIndexRunes} {
			for _, suffix := range []string{"", ".otel"} {
				require.Equal(t,
					referenceSanitizeDataStreamField(in, disallowed, suffix),
					sanitizeDataStreamField(in, disallowed, suffix),
					"input %q disallowed %q suffix %q", in, disallowed, suffix)
			}
		}
	}
}

func TestNewDataStreamIndexWithSuffix(t *testing.T) {
	idx := elasticsearch.NewDataStreamIndexWithSuffix("logs", "app", ".otel", "default")
	assert.Equal(t, elasticsearch.Index{
		Index: "logs-app.otel-default", Type: "logs", Dataset: "app.otel", Namespace: "default",
	}, idx)
	assert.Equal(t, elasticsearch.Index{
		Index: "logs-app-default", Type: "logs", Dataset: "app", Namespace: "default",
	}, elasticsearch.NewDataStreamIndex("logs", "app", "default"))
}

func TestRouteRecordAllocs(t *testing.T) {
	res := pcommon.NewResource()
	scope := pcommon.NewInstrumentationScope()
	attrs := pcommon.NewMap()
	attrs.PutStr("data_stream.dataset", "my.app")
	allocs := testing.AllocsPerRun(100, func() {
		_, _ = routeRecord(res, scope, attrs, MappingOTel, defaultDataStreamTypeLogs)
	})
	assert.LessOrEqual(t, allocs, float64(1))
}

func BenchmarkRouteRecord(b *testing.B) {
	res := pcommon.NewResource()
	scope := pcommon.NewInstrumentationScope()
	attrs := pcommon.NewMap()
	attrs.PutStr("data_stream.dataset", "my.app")
	b.ReportAllocs()
	for b.Loop() {
		_, _ = routeRecord(res, scope, attrs, MappingOTel, defaultDataStreamTypeLogs)
	}
}
