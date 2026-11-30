// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunkhecexporter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/splunkhecexporter/internal/metadata"
	translator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/splunk"
)

func TestLogsRequestConverterCreatesHECEvents(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	cfg.DisableCompression = true
	c := newLogsClient(exportertest.NewNopSettings(metadata.Type), cfg)
	logs := plog.NewLogs()
	logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("hello")

	request, err := newLogsRequestConverter(c)(t.Context(), logs)
	require.NoError(t, err)
	req := request.(*hecRequest)
	require.Len(t, req.events, 1)

	var event translator.Event
	require.NoError(t, json.Unmarshal(req.events[0], &event))
	require.Equal(t, "hello", event.Event)

	worker := &captureHECWorker{}
	c.hecWorker = worker
	require.NoError(t, newHECRequestPusher(c)(t.Context(), req))
	require.Len(t, worker.bodies, 1)
	require.JSONEq(t, strings.TrimSpace(string(req.events[0])), strings.TrimSpace(worker.bodies[0]))
}

func TestSignalRequestConvertersCreateHECEvents(t *testing.T) {
	cfg := createDefaultConfig().(*Config)
	set := exportertest.NewNopSettings(metadata.Type)
	client := newClient(set, cfg, cfg.MaxContentLengthLogs)

	traceData := ptrace.NewTraces()
	traceData.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	traces, err := newTracesRequestConverter(client)(t.Context(), traceData)
	require.NoError(t, err)
	require.Positive(t, traces.ItemsCount())

	metricData := pmetric.NewMetrics()
	metric := metricData.ResourceMetrics().AppendEmpty().ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("test")
	metric.SetEmptyGauge().DataPoints().AppendEmpty().SetDoubleValue(1)
	metrics, err := newMetricsRequestConverter(client)(t.Context(), metricData)
	require.NoError(t, err)
	require.Positive(t, metrics.ItemsCount())

	profileData := pprofile.NewProfiles()
	dict := profileData.Dictionary()
	dict.StackTable().AppendEmpty()
	dict.StringTable().Append("")
	dict.StringTable().Append("cpu")
	dict.StringTable().Append("nanoseconds")
	profile := profileData.ResourceProfiles().AppendEmpty().ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
	profile.SampleType().SetTypeStrindex(1)
	profile.SampleType().SetUnitStrindex(2)
	profile.Samples().AppendEmpty().Values().Append(1)
	profiles, err := newProfilesRequestConverter(client)(t.Context(), profileData)
	require.NoError(t, err)
	require.Positive(t, profiles.ItemsCount())
}

type captureHECWorker struct {
	bodies []string
}

func (w *captureHECWorker) send(_ context.Context, buf buffer, _ map[string]string) error {
	w.bodies = append(w.bodies, string(buf.Bytes()))
	return nil
}

func TestLogsRequestMergeSplitByItems(t *testing.T) {
	request := &hecRequest{events: [][]byte{[]byte("one\n"), []byte("two\n"), []byte("three\n")}}

	requests, err := request.MergeSplit(
		t.Context(), 2, exporterhelper.RequestSizerTypeItems, nil,
	)
	require.NoError(t, err)
	require.Len(t, requests, 2)
	require.Equal(t, 2, requests[0].ItemsCount())
	require.Equal(t, 1, requests[1].ItemsCount())
	require.Equal(t, 3, request.ItemsCount(), "MergeSplit must not mutate the source request")
}

func TestLogsRequestMergeSplitByBytes(t *testing.T) {
	request := &hecRequest{events: [][]byte{[]byte("one\n"), []byte("two\n"), []byte("three\n")}}

	requests, err := request.MergeSplit(
		t.Context(), 8, exporterhelper.RequestSizerTypeBytes, nil,
	)
	require.NoError(t, err)
	require.Len(t, requests, 2)
	require.LessOrEqual(t, requests[0].BytesSize(), 8)
	require.Equal(t, 3, requests[0].ItemsCount()+requests[1].ItemsCount())
}

func TestLogsRequestMergeSplitRejectsDifferentType(t *testing.T) {
	_, err := (&hecRequest{}).MergeSplit(
		t.Context(), 0, exporterhelper.RequestSizerTypeItems, fakeRequest{},
	)
	require.Error(t, err)
}

type fakeRequest struct{}

func (fakeRequest) ItemsCount() int { return 0 }
func (fakeRequest) BytesSize() int  { return 0 }
func (fakeRequest) MergeSplit(_ context.Context, _ int, _ exporterhelper.RequestSizerType, _ xexporterhelper.Request) ([]xexporterhelper.Request, error) {
	return nil, nil
}
