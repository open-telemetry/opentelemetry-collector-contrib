// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package apmstats

import (
	"testing"
	"time"

	pb "github.com/DataDog/datadog-agent/pkg/proto/pbgo/trace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
)

func TestSanitizeUTF8(t *testing.T) {
	sp := &pb.StatsPayload{
		AgentHostname: "host\xff",
		Stats: []*pb.ClientStatsPayload{{
			Hostname: "valid",
			Tags:     []string{"ok:tag", "bad:\xfe"},
			Stats: []*pb.ClientStatsBucket{{
				Stats: []*pb.ClientGroupedStats{{
					Service:  "svc\xc3\x28",
					Resource: "GET /résumé",
					PeerTags: []string{"peer:\xff"},
				}},
			}},
		}},
	}
	_, err := proto.Marshal(sp)
	require.Error(t, err)

	sanitizeUTF8(sp.ProtoReflect())

	_, err = proto.Marshal(sp)
	require.NoError(t, err)
	assert.Equal(t, "host�", sp.AgentHostname)
	assert.Equal(t, "valid", sp.Stats[0].Hostname)
	assert.Equal(t, []string{"ok:tag", "bad:�"}, sp.Stats[0].Tags)
	gs := sp.Stats[0].Stats[0].Stats[0]
	assert.Equal(t, "svc�(", gs.Service)
	assert.Equal(t, "GET /résumé", gs.Resource)
	assert.Equal(t, []string{"peer:�"}, gs.PeerTags)
}

func TestInvalidUTF8SpanDoesNotDropStats(t *testing.T) {
	connector, metricsSink := createConnector(t)
	require.NoError(t, connector.Start(t.Context(), componenttest.NewNopHost()))
	defer func() {
		_ = connector.Shutdown(t.Context())
	}()

	td := ptrace.NewTraces()
	for i, svc := range []string{"valid-service", "other-service"} {
		rs := td.ResourceSpans().AppendEmpty()
		rs.Resource().Attributes().PutStr("service.name", svc)
		span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		fillSpanOne(span)
		span.SetTraceID([16]byte{byte(i + 1)})
		span.SetSpanID([8]byte{byte(i + 1)})
		if i == 1 {
			span.Attributes().PutStr("resource.name", "invalid-\xff-resource")
		}
	}
	require.NoError(t, connector.ConsumeTraces(t.Context(), td))

	require.Eventually(t, func() bool {
		return len(metricsSink.AllMetrics()) > 0
	}, 10*time.Second, 100*time.Millisecond)

	ch := make(chan []byte, 100)
	tr := newTranslatorWithStatsChannel(t, zap.NewNop(), ch)
	_, err := tr.MapMetrics(t.Context(), metricsSink.AllMetrics()[0], nil, nil)
	require.NoError(t, err)
	sp := &pb.StatsPayload{}
	require.NoError(t, proto.Unmarshal(<-ch, sp))

	resources := map[string]string{}
	for _, csp := range sp.Stats {
		for _, b := range csp.Stats {
			for _, gs := range b.Stats {
				resources[gs.Service] = gs.Resource
			}
		}
	}
	assert.Equal(t, map[string]string{
		"valid-service": "operationA",
		"other-service": "invalid-\uFFFD-resource",
	}, resources)
}
