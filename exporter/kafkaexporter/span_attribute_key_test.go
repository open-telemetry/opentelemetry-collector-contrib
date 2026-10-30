// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaexporter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/testdata"
)

func TestPartitionTracesBySpanAttributesExporter(t *testing.T) {
	const attrKey = "pod.ip"

	t.Run("uniform attribute fast path", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.PartitionTracesBySpanAttributes = []string{attrKey}
		exp, fakeCluster := newKgoMockTracesExporter(t, *config,
			componenttest.NewNopHost(), config.Traces.Topic)
		defer fakeCluster.Close()

		input := testdata.GenerateTraces(2)
		setSpanAttributeOnAll(input, attrKey, "10.0.0.1")

		require.NoError(t, exp.exportData(t.Context(), input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Traces.Topic, 1)
		require.Len(t, records, 1)
		assert.Equal(t, []byte("10.0.0.1"), records[0].Key)
	})

	t.Run("different attributes split records", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.PartitionTracesBySpanAttributes = []string{attrKey}
		exp, fakeCluster := newKgoMockTracesExporter(t, *config,
			componenttest.NewNopHost(), config.Traces.Topic)
		defer fakeCluster.Close()

		input := ptrace.NewTraces()
		for _, ip := range []string{"10.0.0.1", "10.0.0.2"} {
			rs := input.ResourceSpans().AppendEmpty()
			span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
			span.SetTraceID(pcommon.TraceID([16]byte{1}))
			span.SetSpanID(pcommon.SpanID([8]byte{1}))
			span.Attributes().PutStr(attrKey, ip)
		}

		require.NoError(t, exp.exportData(t.Context(), input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Traces.Topic, 2)
		require.Len(t, records, 2)
		keys := map[string]struct{}{
			string(records[0].Key): {},
			string(records[1].Key): {},
		}
		assert.Contains(t, keys, "10.0.0.1")
		assert.Contains(t, keys, "10.0.0.2")
	})

	t.Run("missing attribute leaves key nil", func(t *testing.T) {
		config := createDefaultConfig().(*Config)
		config.PartitionTracesBySpanAttributes = []string{attrKey}
		exp, fakeCluster := newKgoMockTracesExporter(t, *config,
			componenttest.NewNopHost(), config.Traces.Topic)
		defer fakeCluster.Close()

		input := testdata.GenerateTraces(1)
		require.NoError(t, exp.exportData(t.Context(), input))

		records := fetchKgoRecords(t, fakeCluster.ListenAddrs(), config.Traces.Topic, 1)
		require.Len(t, records, 1)
		assert.Nil(t, records[0].Key)
	})
}

func TestPartitionTracesBySpanAttributes(t *testing.T) {
	attrKey := "pod.ip"

	t.Run("single key value does not split", func(t *testing.T) {
		td := testdata.GenerateTraces(2)
		setSpanAttributeOnAll(td, attrKey, "10.0.0.1")

		var count int
		for key, split := range partitionTracesBySpanAttributes(td, []string{attrKey}) {
			count++
			assert.Equal(t, []byte("10.0.0.1"), key)
			assert.Equal(t, td, split)
		}
		assert.Equal(t, 1, count)
	})

	t.Run("multiple key values split", func(t *testing.T) {
		td := ptrace.NewTraces()
		for _, ip := range []string{"10.0.0.1", "10.0.0.2"} {
			span := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
			span.Attributes().PutStr(attrKey, ip)
		}

		keys := map[string]int{}
		for key, split := range partitionTracesBySpanAttributes(td, []string{attrKey}) {
			keys[string(key)] += split.SpanCount()
		}
		assert.Equal(t, map[string]int{"10.0.0.1": 1, "10.0.0.2": 1}, keys)
	})

	t.Run("multiple attribute keys are joined", func(t *testing.T) {
		td := ptrace.NewTraces()
		span := td.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.Attributes().PutStr("pod.ip", "10.0.0.1")
		span.Attributes().PutStr("k8s.pod.name", "pod-a")

		var count int
		for key, split := range partitionTracesBySpanAttributes(td, []string{"pod.ip", "k8s.pod.name"}) {
			count++
			assert.Equal(t, []byte("10.0.0.1\x00\x01pod-a"), key)
			assert.Equal(t, 1, split.SpanCount())
		}
		assert.Equal(t, 1, count)
	})

	t.Run("same key across scopes stays split by default", func(t *testing.T) {
		td := tracesWithRepeatedAttributesInDifferentScopes(attrKey)

		keyRecords := map[string]int{}
		keySpans := map[string]int{}
		for key, split := range partitionTracesBySpanAttributes(td, []string{attrKey}) {
			keyRecords[string(key)]++
			keySpans[string(key)] += split.SpanCount()
		}
		assert.Equal(t, map[string]int{"bucket-1": 2, "bucket-2": 2}, keyRecords)
		assert.Equal(t, map[string]int{"bucket-1": 2, "bucket-2": 2}, keySpans)
	})
}

func tracesWithRepeatedAttributesInDifferentScopes(attrKey string) ptrace.Traces {
	td := ptrace.NewTraces()
	var spanID byte
	for i := 0; i < 2; i++ {
		rs := td.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("service.name", "svc")
		ss := rs.ScopeSpans().AppendEmpty()
		ss.Scope().SetName("scope")
		for _, attrValue := range []string{"bucket-1", "bucket-2"} {
			spanID++
			span := ss.Spans().AppendEmpty()
			span.SetTraceID(pcommon.TraceID([16]byte{spanID}))
			span.SetSpanID(pcommon.SpanID([8]byte{spanID}))
			span.Attributes().PutStr(attrKey, attrValue)
		}
	}
	return td
}

func setSpanAttributeOnAll(td ptrace.Traces, key, value string) {
	for i := 0; i < td.ResourceSpans().Len(); i++ {
		rs := td.ResourceSpans().At(i)
		for j := 0; j < rs.ScopeSpans().Len(); j++ {
			ils := rs.ScopeSpans().At(j)
			for k := 0; k < ils.Spans().Len(); k++ {
				ils.Spans().At(k).Attributes().PutStr(key, value)
			}
		}
	}
}

func TestConfigValidatePartitionTracesBySpanAttributesExclusive(t *testing.T) {
	t.Run("with partition_traces_by_id", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.PartitionTracesByID = true
		cfg.PartitionTracesBySpanAttributes = []string{"pod.ip"}
		assert.ErrorIs(t, cfg.Validate(), errTracesPartitionKeyExclusive)
	})

	t.Run("with message_key_from_metadata_key", func(t *testing.T) {
		cfg := createDefaultConfig().(*Config)
		cfg.Traces.MessageKeyFromMetadataKey = "pod_ip"
		cfg.PartitionTracesBySpanAttributes = []string{"pod.ip"}
		assert.ErrorIs(t, cfg.Validate(), errTracesPartitionKeyExclusive)
	})
}
