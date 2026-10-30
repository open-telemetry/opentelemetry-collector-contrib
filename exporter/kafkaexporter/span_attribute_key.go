// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter"

import (
	"bytes"
	"iter"
	"sync"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// spanAttributeKeySeparator matches batchperresourceattr's composite key separator.
var spanAttributeKeySeparator = string([]byte{0x0, 0x1})

var spanAttributeKeyBufPool = sync.Pool{
	New: func() any {
		return new(bytes.Buffer)
	},
}

func spanAttributesMessageKey(attrs pcommon.Map, keys []string, buf *bytes.Buffer) []byte {
	buf.Reset()
	for i, k := range keys {
		if i > 0 {
			buf.WriteString(spanAttributeKeySeparator)
		}
		if v, ok := attrs.Get(k); ok {
			buf.WriteString(v.AsString())
		}
	}
	if buf.Len() == 0 {
		return nil
	}
	return bytes.Clone(buf.Bytes())
}

type tracesPartition struct {
	key []byte
	td  ptrace.Traces
}

func partitionTracesBySpanAttributes(td ptrace.Traces, attrKeys []string) iter.Seq2[[]byte, ptrace.Traces] {
	return func(yield func([]byte, ptrace.Traces) bool) {
		buf := spanAttributeKeyBufPool.Get().(*bytes.Buffer)
		defer spanAttributeKeyBufPool.Put(buf)

		uniqueKeys := make(map[string]struct{})
		var firstKey []byte

		for i := 0; i < td.ResourceSpans().Len(); i++ {
			rs := td.ResourceSpans().At(i)
			for j := 0; j < rs.ScopeSpans().Len(); j++ {
				ils := rs.ScopeSpans().At(j)
				for k := 0; k < ils.Spans().Len(); k++ {
					key := spanAttributesMessageKey(ils.Spans().At(k).Attributes(), attrKeys, buf)
					if len(key) == 0 {
						continue
					}
					ks := string(key)
					if _, ok := uniqueKeys[ks]; !ok {
						uniqueKeys[ks] = struct{}{}
						if firstKey == nil {
							firstKey = bytes.Clone(key)
						}
					}
				}
			}
		}

		if len(uniqueKeys) == 0 {
			yield(nil, td)
			return
		}
		if len(uniqueKeys) == 1 {
			yield(firstKey, td)
			return
		}

		var partitions []tracesPartition
		for i := 0; i < td.ResourceSpans().Len(); i++ {
			rs := td.ResourceSpans().At(i)
			for j := 0; j < rs.ScopeSpans().Len(); j++ {
				ils := rs.ScopeSpans().At(j)
				batches := map[string]int{}

				for k := 0; k < ils.Spans().Len(); k++ {
					span := ils.Spans().At(k)
					key := spanAttributesMessageKey(span.Attributes(), attrKeys, buf)
					ks := string(key)

					idx, ok := batches[ks]
					if !ok {
						trace := ptrace.NewTraces()
						newRS := trace.ResourceSpans().AppendEmpty()
						rs.Resource().CopyTo(newRS.Resource())
						newRS.SetSchemaUrl(rs.SchemaUrl())
						newILS := newRS.ScopeSpans().AppendEmpty()
						ils.Scope().CopyTo(newILS.Scope())
						newILS.SetSchemaUrl(ils.SchemaUrl())
						batches[ks] = len(partitions)
						partitions = append(partitions, tracesPartition{key: bytes.Clone(key), td: trace})
						idx = batches[ks]
					}

					tgt := partitions[idx].td.ResourceSpans().At(0).ScopeSpans().At(0).Spans().AppendEmpty()
					span.CopyTo(tgt)
				}
			}
		}

		for _, part := range partitions {
			if !yield(part.key, part.td) {
				return
			}
		}
	}
}
