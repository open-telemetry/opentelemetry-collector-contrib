// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package apmstats

import (
	"strings"
	"testing"
	"time"

	pb "github.com/DataDog/datadog-agent/pkg/proto/pbgo/trace"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestSanitizeUTF8(t *testing.T) {
	newPayload := func(s string) *pb.StatsPayload {
		return &pb.StatsPayload{
			AgentHostname: s,
			Stats: []*pb.ClientStatsPayload{{
				Hostname: s,
				Tags:     []string{"zone:my-zone", s},
				Stats: []*pb.ClientStatsBucket{{
					Stats: []*pb.ClientGroupedStats{{
						Service:   "valid-service",
						Resource:  s,
						Type:      s,
						PeerTags:  []string{s, "db.system:postgres"},
						OkSummary: []byte(s),
					}},
				}},
			}},
		}
	}

	got := newPayload("a\xffb")
	_, err := proto.Marshal(got)
	require.Error(t, err)

	sanitizeUTF8(got.ProtoReflect())
	_, err = proto.Marshal(got)
	require.NoError(t, err)

	want := newPayload("a�b")
	// bytes fields are not subject to UTF-8 validation and must be left untouched
	want.Stats[0].Stats[0].Stats[0].OkSummary = []byte("a\xffb")
	assert.Empty(t, cmp.Diff(want, got, protocmp.Transform()))

	t.Run("valid strings are untouched", func(t *testing.T) {
		got := newPayload("é�")
		sanitizeUTF8(got.ProtoReflect())
		assert.Empty(t, cmp.Diff(newPayload("é�"), got, protocmp.Transform()))
	})
}

func TestInvalidUTF8SpanDoesNotDropStats(t *testing.T) {
	connector, metricsSink := createConnector(t)
	require.NoError(t, connector.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		require.NoError(t, connector.Shutdown(t.Context()))
	}()

	type span struct {
		name    string
		host    string
		kind    ptrace.SpanKind
		attrs   map[string]string
		wantRes string
	}
	spans := map[string]span{
		"valid-service": {
			name:    "operationA",
			host:    "valid-host",
			kind:    ptrace.SpanKindServer,
			wantRes: "operationA",
		},
		"invalid-name-service": {
			name:    "\xff",
			host:    "valid-host",
			kind:    ptrace.SpanKindServer,
			wantRes: "�",
		},
		// The resource name defaults to the span name and is truncated to 5000 bytes
		// upstream, which can cut a valid multi-byte character in half.
		"truncated-name-service": {
			name:    strings.Repeat("a", 4999) + "é",
			host:    "valid-host",
			kind:    ptrace.SpanKindServer,
			wantRes: strings.Repeat("a", 4999) + "�",
		},
		"invalid-resource-service": {
			name:    "operationA",
			host:    "valid-host",
			kind:    ptrace.SpanKindServer,
			attrs:   map[string]string{"resource.name": "invalid-\xff-resource"},
			wantRes: "invalid-�-resource",
		},
		"invalid-attrs-service": {
			name: "operationA",
			host: "host\xff",
			kind: ptrace.SpanKindClient,
			attrs: map[string]string{
				"span.type": "type\xff",
				"db.system": "db\xff",
			},
			wantRes: "operationA",
		},
	}

	td := ptrace.NewTraces()
	i := 0
	for svc, s := range spans {
		i++
		rs := td.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("service.name", svc)
		rs.Resource().Attributes().PutStr("host.name", s.host)
		sp := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		fillSpanOne(sp)
		sp.SetTraceID([16]byte{byte(i)})
		sp.SetSpanID([8]byte{byte(i)})
		sp.SetName(s.name)
		sp.SetKind(s.kind)
		for k, v := range s.attrs {
			sp.Attributes().PutStr(k, v)
		}
	}
	require.NoError(t, connector.ConsumeTraces(t.Context(), td))

	require.Eventually(t, func() bool {
		return len(metricsSink.AllMetrics()) > 0
	}, 10*time.Second, 100*time.Millisecond, "the stats payload was dropped")

	ch := make(chan []byte, 100)
	tr := newTranslatorWithStatsChannel(t, zap.NewNop(), ch)
	_, err := tr.MapMetrics(t.Context(), metricsSink.AllMetrics()[0], nil, nil)
	require.NoError(t, err)
	sp := &pb.StatsPayload{}
	require.NoError(t, proto.Unmarshal(<-ch, sp))

	gotResources := map[string]string{}
	for _, csp := range sp.Stats {
		for _, b := range csp.Stats {
			for _, gs := range b.Stats {
				gotResources[gs.Service] = gs.Resource
				if gs.Service == "invalid-attrs-service" {
					assert.Equal(t, "host�", csp.Hostname)
					assert.Equal(t, "type�", gs.Type)
					assert.Equal(t, []string{"db.system:db�"}, gs.PeerTags)
				} else {
					assert.Equal(t, "valid-host", csp.Hostname)
				}
			}
		}
	}
	wantResources := map[string]string{}
	for svc, s := range spans {
		wantResources[svc] = s.wantRes
	}
	assert.Equal(t, wantResources, gotResources)
}
