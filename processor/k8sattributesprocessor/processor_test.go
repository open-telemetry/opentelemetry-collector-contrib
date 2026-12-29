// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sattributesprocessor

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/consumer/xconsumer"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processortest"
	"go.opentelemetry.io/collector/processor/xprocessor"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/kube"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor/internal/metadatatest"
)

func newPodIdentifier(from, name, value string) kube.PodIdentifier {
	if from == kube.ConnectionSource {
		return kube.PodIdentifier{
			kube.PodIdentifierAttributeFromConnection(value),
		}
	}

	return kube.PodIdentifier{
		kube.PodIdentifierAttributeFromResourceAttribute(name, value),
	}
}

func newTracesProcessor(cfg component.Config, next consumer.Traces, options ...option) (processor.Traces, error) {
	opts := options
	opts = append(opts, withKubeClientProvider(newFakeClient))
	set := processortest.NewNopSettings(metadata.Type)
	return createTracesProcessorWithOptions(
		context.Background(),
		set,
		cfg,
		next,
		opts...,
	)
}

func newMetricsProcessor(cfg component.Config, nextMetricsConsumer consumer.Metrics, options ...option) (processor.Metrics, error) {
	opts := options
	opts = append(opts, withKubeClientProvider(newFakeClient))
	set := processortest.NewNopSettings(metadata.Type)
	return createMetricsProcessorWithOptions(
		context.Background(),
		set,
		cfg,
		nextMetricsConsumer,
		opts...,
	)
}

func newLogsProcessor(cfg component.Config, nextLogsConsumer consumer.Logs, options ...option) (processor.Logs, error) {
	opts := options
	opts = append(opts, withKubeClientProvider(newFakeClient))
	set := processortest.NewNopSettings(metadata.Type)
	return createLogsProcessorWithOptions(
		context.Background(),
		set,
		cfg,
		nextLogsConsumer,
		opts...,
	)
}

func newProfilesProcessor(cfg component.Config, nextProfilesConsumer xconsumer.Profiles, options ...option) (xprocessor.Profiles, error) {
	opts := options
	opts = append(opts, withKubeClientProvider(newFakeClient))
	set := processortest.NewNopSettings(metadata.Type)
	return createProfilesProcessorWithOptions(
		context.Background(),
		set,
		cfg,
		nextProfilesConsumer,
		opts...,
	)
}

// withKubeClientProvider sets the specific implementation for getting K8s Client instances
func withKubeClientProvider(kcp kube.ClientProvider) option {
	return func(p *kubernetesprocessor) error {
		return p.initKubeClient(p.telemetrySettings, kcp)
	}
}

// withExtractKubernetesProcessorInto allows to pull the internal model easily even when processorhelper factory is used
func withExtractKubernetesProcessorInto(kp **kubernetesprocessor) option {
	return func(p *kubernetesprocessor) error {
		*kp = p
		return nil
	}
}

type multiTest struct {
	t *testing.T

	tp processor.Traces
	mp processor.Metrics
	lp processor.Logs
	pp xprocessor.Profiles

	nextTrace    *consumertest.TracesSink
	nextMetrics  *consumertest.MetricsSink
	nextLogs     *consumertest.LogsSink
	nextProfiles *consumertest.ProfilesSink

	kpMetrics  *kubernetesprocessor
	kpTrace    *kubernetesprocessor
	kpLogs     *kubernetesprocessor
	kpProfiles *kubernetesprocessor
}

func newMultiTest(
	t *testing.T,
	cfg component.Config,
	errFunc func(err error),
	options ...option,
) *multiTest {
	m := &multiTest{
		t:            t,
		nextTrace:    new(consumertest.TracesSink),
		nextMetrics:  new(consumertest.MetricsSink),
		nextLogs:     new(consumertest.LogsSink),
		nextProfiles: new(consumertest.ProfilesSink),
	}

	checkStart := func(p component.Component) {
		t.Helper()
		require.NotNil(t, p)
		err := p.Start(t.Context(), componenttest.NewNopHost())
		if errFunc != nil {
			errFunc(err)
		} else {
			require.NoError(t, err)
		}
	}

	tp, err := newTracesProcessor(cfg, m.nextTrace, append(options, withExtractKubernetesProcessorInto(&m.kpTrace))...)
	require.NoError(t, err)
	checkStart(tp)

	mp, err := newMetricsProcessor(cfg, m.nextMetrics, append(options, withExtractKubernetesProcessorInto(&m.kpMetrics))...)
	require.NoError(t, err)
	checkStart(mp)

	lp, err := newLogsProcessor(cfg, m.nextLogs, append(options, withExtractKubernetesProcessorInto(&m.kpLogs))...)
	require.NoError(t, err)
	checkStart(lp)

	pp, err := newProfilesProcessor(cfg, m.nextProfiles, append(options, withExtractKubernetesProcessorInto(&m.kpProfiles))...)
	require.NoError(t, err)
	checkStart(pp)

	m.tp = tp
	m.mp = mp
	m.lp = lp
	m.pp = pp

	// Register cleanup to shutdown all processors
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if m.tp != nil {
			_ = m.tp.Shutdown(ctx)
		}
		if m.mp != nil {
			_ = m.mp.Shutdown(ctx)
		}
		if m.lp != nil {
			_ = m.lp.Shutdown(ctx)
		}
		if m.pp != nil {
			_ = m.pp.Shutdown(ctx)
		}
	})

	return m
}

func (m *multiTest) testConsume(
	ctx context.Context,
	traces ptrace.Traces,
	metrics pmetric.Metrics,
	logs plog.Logs,
	profiles pprofile.Profiles,
	errFunc func(err error),
) {
	errs := []error{
		m.tp.ConsumeTraces(ctx, traces),
		m.mp.ConsumeMetrics(ctx, metrics),
		m.lp.ConsumeLogs(ctx, logs),
		m.pp.ConsumeProfiles(ctx, profiles),
	}

	for _, err := range errs {
		if errFunc != nil {
			errFunc(err)
		}
	}
}

func (m *multiTest) kubernetesProcessorOperation(kpOp func(kp *kubernetesprocessor)) {
	kpOp(m.kpTrace)
	kpOp(m.kpMetrics)
	kpOp(m.kpLogs)
	kpOp(m.kpProfiles)
}

func (m *multiTest) assertBatchesLen(batchesLen int) {
	require.Len(m.t, m.nextTrace.AllTraces(), batchesLen)
	require.Len(m.t, m.nextMetrics.AllMetrics(), batchesLen)
	require.Len(m.t, m.nextLogs.AllLogs(), batchesLen)
	require.Len(m.t, m.nextProfiles.AllProfiles(), batchesLen)
}

func (m *multiTest) assertResourceObjectLen(batchNo int) {
	assert.Equal(m.t, 1, m.nextTrace.AllTraces()[batchNo].ResourceSpans().Len())
	assert.Equal(m.t, 1, m.nextMetrics.AllMetrics()[batchNo].ResourceMetrics().Len())
	assert.Equal(m.t, 1, m.nextLogs.AllLogs()[batchNo].ResourceLogs().Len())
	assert.Equal(m.t, 1, m.nextProfiles.AllProfiles()[batchNo].ResourceProfiles().Len())
}

func (m *multiTest) assertResourceAttributesLen(batchNo, attrsLen int) {
	assert.Equal(m.t, attrsLen, m.nextTrace.AllTraces()[batchNo].ResourceSpans().At(0).Resource().Attributes().Len())
	assert.Equal(m.t, attrsLen, m.nextMetrics.AllMetrics()[batchNo].ResourceMetrics().At(0).Resource().Attributes().Len())
	assert.Equal(m.t, attrsLen, m.nextLogs.AllLogs()[batchNo].ResourceLogs().At(0).Resource().Attributes().Len())
	assert.Equal(m.t, attrsLen, m.nextProfiles.AllProfiles()[batchNo].ResourceProfiles().At(0).Resource().Attributes().Len())
}

func (m *multiTest) assertResource(batchNum int, resourceFunc func(res pcommon.Resource)) {
	rss := m.nextTrace.AllTraces()[batchNum].ResourceSpans()
	r := rss.At(0).Resource()

	if resourceFunc != nil {
		resourceFunc(r)
	}
}

func TestNewProcessor(t *testing.T) {
	cfg := NewFactory().CreateDefaultConfig()

	newMultiTest(t, cfg, nil)
}

func TestProcessorBadClientProvider(t *testing.T) {
	clientProvider := func(_ component.TelemetrySettings, _ k8sconfig.APIConfig, _ kube.ExtractionRules, _ kube.Filters, _ []kube.Association, _ kube.Excludes, _ kube.APIClientsetProvider, _ kube.InformersFactoryList, _ bool, _, _, _ time.Duration, _ kube.KubeletConfig) (kube.Client, error) {
		return nil, errors.New("bad client error")
	}

	newMultiTest(t, NewFactory().CreateDefaultConfig(), func(err error) {
		require.EqualError(t, err, "bad client error")
	}, withKubeClientProvider(clientProvider))
}

type generateResourceFunc func(res pcommon.Resource)

func generateTraces(resourceFunc ...generateResourceFunc) ptrace.Traces {
	t := ptrace.NewTraces()
	rs := t.ResourceSpans().AppendEmpty()
	for _, resFun := range resourceFunc {
		res := rs.Resource()
		resFun(res)
	}
	span := rs.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
	span.SetName("foobar")
	return t
}

func generateMetrics(resourceFunc ...generateResourceFunc) pmetric.Metrics {
	m := pmetric.NewMetrics()
	ms := m.ResourceMetrics().AppendEmpty()
	for _, resFun := range resourceFunc {
		res := ms.Resource()
		resFun(res)
	}
	metric := ms.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty()
	metric.SetName("foobar")
	return m
}

func generateLogs(resourceFunc ...generateResourceFunc) plog.Logs {
	l := plog.NewLogs()
	ls := l.ResourceLogs().AppendEmpty()
	for _, resFun := range resourceFunc {
		res := ls.Resource()
		resFun(res)
	}
	ls.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	return l
}

func generateProfiles(resourceFunc ...generateResourceFunc) pprofile.Profiles {
	p := pprofile.NewProfiles()
	ps := p.ResourceProfiles().AppendEmpty()
	for _, resFun := range resourceFunc {
		res := ps.Resource()
		resFun(res)
	}
	ps.ScopeProfiles().AppendEmpty().Profiles().AppendEmpty()
	return p
}

func withPassthroughIP(passthroughIP string) generateResourceFunc {
	return func(res pcommon.Resource) {
		res.Attributes().PutStr("k8s.pod.ip", passthroughIP)
	}
}

func withHostname(hostname string) generateResourceFunc {
	return func(res pcommon.Resource) {
		res.Attributes().PutStr("host.name", hostname)
	}
}

func withPodUID(uid string) generateResourceFunc {
	return func(res pcommon.Resource) {
		res.Attributes().PutStr("k8s.pod.uid", uid)
	}
}

func withHPAUID(uid string) generateResourceFunc {
	return func(res pcommon.Resource) {
		res.Attributes().PutStr("k8s.hpa.uid", uid)
	}
}

func withContainerName(containerName string) generateResourceFunc {
	return func(res pcommon.Resource) {
		res.Attributes().PutStr("k8s.container.name", containerName)
	}
}

func withContainerID(id string) generateResourceFunc {
	return func(res pcommon.Resource) {
		res.Attributes().PutStr("container.id", id)
	}
}

func withContainerRunID(containerRunID string) generateResourceFunc {
	return func(res pcommon.Resource) {
		res.Attributes().PutStr("k8s.container.restart_count", containerRunID)
	}
}

func withContainerImageTags(tags []string) generateResourceFunc {
	return func(res pcommon.Resource) {
		sliceVal := res.Attributes().PutEmptySlice("container.image.tags")
		for _, tag := range tags {
			sliceVal.AppendEmpty().SetStr(tag)
		}
	}
}

type strAddr string

func (strAddr) String() string {
	return "1.1.1.1:3200"
}

func (strAddr) Network() string {
	return "tcp"
}

func TestPassthroughIPDetectionFromContext(t *testing.T) {
	addresses := []net.Addr{
		&net.IPAddr{
			IP: net.IPv4(1, 1, 1, 1),
		},
		&net.TCPAddr{
			IP:   net.IPv4(1, 1, 1, 1),
			Port: 3200,
		},
		&net.UDPAddr{
			IP:   net.IPv4(1, 1, 1, 1),
			Port: 3200,
		},
		strAddr("1.1.1.1:3200"),
	}
	for _, addr := range addresses {
		m := newMultiTest(t, NewFactory().CreateDefaultConfig(), nil, withPassthrough())
		ctx := client.NewContext(t.Context(), client.Info{
			Addr: addr,
		})
		m.testConsume(
			ctx,
			generateTraces(),
			generateMetrics(),
			generateLogs(),
			generateProfiles(),
			func(err error) {
				assert.NoError(t, err)
			},
		)

		m.assertBatchesLen(1)
		m.assertResourceObjectLen(0)
		m.assertResource(0, func(r pcommon.Resource) {
			require.Positive(t, r.Attributes().Len())
			assertResourceHasStringAttribute(t, r, "k8s.pod.ip", "1.1.1.1")
		})
	}
}

func TestNilBatch(t *testing.T) {
	m := newMultiTest(t, NewFactory().CreateDefaultConfig(), nil)
	m.testConsume(
		t.Context(),
		ptrace.NewTraces(),
		pmetric.NewMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
}

func TestProcessorNoAttrs(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
		withExtractMetadata("k8s.pod.name"),
	)

	ctx := client.NewContext(t.Context(), client.Info{
		Addr: &net.IPAddr{
			IP: net.IPv4(1, 1, 1, 1),
		},
	})

	// pod doesn't have attrs to add
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		pi := kube.PodIdentifier{
			kube.PodIdentifierAttributeFromConnection("1.1.1.1"),
		}
		kp.kc.(*fakeClient).Pods[pi] = &kube.Pod{Name: "PodA"}
	})

	m.testConsume(
		ctx,
		generateTraces(),
		generateMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResourceAttributesLen(0, 0)

	// attrs should be added now
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		pi := kube.PodIdentifier{
			kube.PodIdentifierAttributeFromConnection("1.1.1.1"),
		}

		kp.kc.(*fakeClient).Pods[pi] = &kube.Pod{
			Name: "PodA",
			Attributes: map[string]string{
				"k":  "v",
				"1":  "2",
				"aa": "b",
			},
		}
	})

	m.testConsume(
		ctx,
		generateTraces(),
		generateMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(2)
	m.assertResourceObjectLen(1)
	m.assertResourceAttributesLen(1, 3)

	// passthrough doesn't add attrs
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.passthroughMode = true
	})
	m.testConsume(
		ctx,
		generateTraces(),
		generateMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(3)
	m.assertResourceObjectLen(2)
	m.assertResourceAttributesLen(2, 1)
}

func TestNoIP(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
	)

	m.testConsume(t.Context(), generateTraces(), generateMetrics(), generateLogs(), generateProfiles(), nil)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(res pcommon.Resource) {
		assert.Equal(t, 0, res.Attributes().Len())
	})
}

func TestIPSourceWithoutPodAssociation(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
		withExtractMetadata("k8s.pod.ip"),
	)

	type testCase struct {
		name, resourceIP, resourceK8SIP, out string
		contextIP                            net.IP
	}

	testCases := []testCase{
		{
			name:          "k8sIP",
			resourceIP:    "1.1.1.1",
			resourceK8SIP: "2.2.2.2",
			contextIP:     net.IPv4(3, 3, 3, 3),
			out:           "2.2.2.2",
		},
		{
			name:       "clientIP",
			resourceIP: "1.1.1.1",
			contextIP:  net.IPv4(3, 3, 3, 3),
			out:        "1.1.1.1",
		},
		{
			name:      "contextIP",
			contextIP: net.IPv4(3, 3, 3, 3),
			out:       "3.3.3.3",
		},
	}

	for i, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.contextIP != nil {
				ctx = client.NewContext(t.Context(), client.Info{
					Addr: &net.IPAddr{
						IP: tc.contextIP,
					},
				})
			}

			traces := generateTraces()
			metrics := generateMetrics()
			logs := generateLogs()
			profiles := generateProfiles()

			resources := []pcommon.Resource{
				traces.ResourceSpans().At(0).Resource(),
				metrics.ResourceMetrics().At(0).Resource(),
			}

			for _, res := range resources {
				if tc.resourceK8SIP != "" {
					res.Attributes().PutStr("k8s.pod.ip", tc.resourceK8SIP)
				}
				if tc.resourceIP != "" {
					res.Attributes().PutStr(clientIPLabelName, tc.resourceIP)
				}
			}

			m.testConsume(ctx, traces, metrics, logs, profiles, nil)
			m.assertBatchesLen(i + 1)
			m.assertResource(i, func(res pcommon.Resource) {
				require.Positive(t, res.Attributes().Len())
				assertResourceHasStringAttribute(t, res, "k8s.pod.ip", tc.out)
			})
		})
	}
}

func TestIPSourceWithPodAssociation(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
	)

	type testCase struct {
		name, labelName, labelValue, outLabel, outValue string
	}

	testCases := []testCase{
		{
			name:       "k8sIP",
			labelName:  "k8s.pod.ip",
			labelValue: "1.1.1.1",
			outLabel:   "k8s.pod.ip",
			outValue:   "1.1.1.1",
		},
		{
			name:       "client IP",
			labelName:  "ip",
			labelValue: "2.2.2.2",
			outLabel:   "ip",
			outValue:   "2.2.2.2",
		},
	}
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "resource_attribute",
						Name: "k8s.pod.ip",
					},
				},
			},
			{
				Sources: []kube.AssociationSource{
					{
						From: "resource_attribute",
						Name: "ip",
					},
				},
			},
			{
				Sources: []kube.AssociationSource{
					{
						From: "resource_attribute",
						Name: "host.name",
					},
				},
			},
		}
	})

	for i, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			traces := generateTraces()
			metrics := generateMetrics()
			logs := generateLogs()
			profiles := generateProfiles()

			resources := []pcommon.Resource{
				traces.ResourceSpans().At(0).Resource(),
				metrics.ResourceMetrics().At(0).Resource(),
				logs.ResourceLogs().At(0).Resource(),
				profiles.ResourceProfiles().At(0).Resource(),
			}

			for _, res := range resources {
				res.Attributes().PutStr(tc.labelName, tc.labelValue)
			}

			m.testConsume(ctx, traces, metrics, logs, profiles, nil)
			m.assertBatchesLen(i + 1)
			m.assertResource(i, func(res pcommon.Resource) {
				require.Positive(t, res.Attributes().Len())
				assertResourceHasStringAttribute(t, res, tc.outLabel, tc.outValue)
			})
		})
	}
}

func TestPodUID(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
	)
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "resource_attribute",
						Name: "k8s.pod.uid",
					},
				},
			},
		}
		kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "ef10d10b-2da5-4030-812e-5f45c1531227")] = &kube.Pod{
			Name: "PodA",
			Attributes: map[string]string{
				"k":  "v",
				"1":  "2",
				"aa": "b",
			},
		}
	})

	m.testConsume(t.Context(),
		generateTraces(withPodUID("ef10d10b-2da5-4030-812e-5f45c1531227")),
		generateMetrics(withPodUID("ef10d10b-2da5-4030-812e-5f45c1531227")),
		generateLogs(withPodUID("ef10d10b-2da5-4030-812e-5f45c1531227")),
		generateProfiles(withPodUID("ef10d10b-2da5-4030-812e-5f45c1531227")),
		nil)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(r pcommon.Resource) {
		require.Positive(t, r.Attributes().Len())
		assertResourceHasStringAttribute(t, r, "k8s.pod.uid", "ef10d10b-2da5-4030-812e-5f45c1531227")
	})
}

func TestAddPodLabels(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
	)

	tests := map[string]map[string]string{
		"1.1.1.1": {
			"pod":         "test-2323",
			"ns":          "default",
			"another tag": "value",
		},
		"2.2.2.2": {
			"pod": "test-12",
		},
	}
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "connection",
					},
				},
			},
		}
	})

	for ip, attrs := range tests {
		m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
			pi := kube.PodIdentifier{
				kube.PodIdentifierAttributeFromConnection(ip),
			}
			kp.kc.(*fakeClient).Pods[pi] = &kube.Pod{Attributes: attrs}
		})
	}

	var i int
	for ip, attrs := range tests {
		ctx := client.NewContext(t.Context(), client.Info{
			Addr: &net.IPAddr{
				IP: net.ParseIP(ip),
			},
		})
		m.testConsume(
			ctx,
			generateTraces(),
			generateMetrics(),
			generateLogs(),
			generateProfiles(),
			func(err error) {
				assert.NoError(t, err)
			},
		)

		m.assertBatchesLen(i + 1)
		m.assertResourceObjectLen(i)
		m.assertResource(i, func(res pcommon.Resource) {
			require.Positive(t, res.Attributes().Len())
			for k, v := range attrs {
				assertResourceHasStringAttribute(t, res, k, v)
			}
		})

		i++
	}
}

func TestAddNamespaceLabels(t *testing.T) {
	m := newMultiTest(
		t,
		func() component.Config {
			cfg := createDefaultConfig().(*Config)
			cfg.Extract.Metadata = []string{"service.namespace"}
			cfg.Extract.Labels = []FieldExtractConfig{
				{
					From: kube.MetadataFromNamespace,
					Key:  "namespace-label",
				},
			}
			return cfg
		}(),
		nil,
	)

	podIP := "1.1.1.1"
	namespaces := map[string]map[string]string{
		"namespace-1": {
			"nslabel": "1",
		},
		"namespace-2": {
			"nslabel": "2",
		},
	}
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "connection",
					},
				},
			},
		}
	})

	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		pi := kube.PodIdentifier{
			kube.PodIdentifierAttributeFromConnection(podIP),
		}
		kp.kc.(*fakeClient).Pods[pi] = &kube.Pod{Name: "test-2323", Namespace: "namespace-1"}
		kp.kc.(*fakeClient).Namespaces = make(map[string]*kube.Namespace)
		for ns, labels := range namespaces {
			kp.kc.(*fakeClient).Namespaces[ns] = &kube.Namespace{Attributes: labels}
		}
	})

	ctx := client.NewContext(t.Context(), client.Info{
		Addr: &net.IPAddr{
			IP: net.ParseIP(podIP),
		},
	})
	m.testConsume(
		ctx,
		generateTraces(),
		generateMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(res pcommon.Resource) {
		assert.Equal(t, 2, res.Attributes().Len())
		assertResourceHasStringAttribute(t, res, "nslabel", "1")
		assertResourceHasStringAttribute(t, res, "service.namespace", "namespace-1")
	})
}

func TestAddHPALabelsAnnotationsWithoutPodIdentifier(t *testing.T) {
	m := newMultiTest(
		t,
		func() component.Config {
			cfg := createDefaultConfig().(*Config)
			cfg.Extract.Metadata = []string{}
			cfg.Extract.Labels = []FieldExtractConfig{
				{From: kube.MetadataFromHPA, Key: "team"},
			}
			cfg.Extract.Annotations = []FieldExtractConfig{
				{From: kube.MetadataFromHPA, Key: "owner"},
			}
			return cfg
		}(),
		nil,
	)

	hpaUID := "hpa-abc"
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.kc.(*fakeClient).HPAs = map[string]*kube.HPA{
			hpaUID: {
				Name: "test-hpa",
				UID:  hpaUID,
				Attributes: map[string]string{
					"k8s.hpa.label.team":       "checkout",
					"k8s.hpa.annotation.owner": "sre",
				},
			},
		}
	})

	m.testConsume(
		t.Context(),
		generateTraces(withHPAUID(hpaUID)),
		generateMetrics(withHPAUID(hpaUID)),
		generateLogs(withHPAUID(hpaUID)),
		generateProfiles(withHPAUID(hpaUID)),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(res pcommon.Resource) {
		assert.Equal(t, 3, res.Attributes().Len())
		assertResourceHasStringAttribute(t, res, "k8s.hpa.uid", hpaUID)
		assertResourceHasStringAttribute(t, res, "k8s.hpa.label.team", "checkout")
		assertResourceHasStringAttribute(t, res, "k8s.hpa.annotation.owner", "sre")
	})
}

func TestServiceNamespaceAnnotationTakesPrecedence(t *testing.T) {
	// This test verifies that when a pod has an explicit service.namespace attribute
	// (e.g., from resource.opentelemetry.io/service.namespace annotation),
	// it should take precedence over the k8s.namespace.name value as per semantic conventions
	m := newMultiTest(
		t,
		func() component.Config {
			cfg := createDefaultConfig().(*Config)
			cfg.Extract.Metadata = []string{"service.namespace", "k8s.pod.ip"}
			return cfg
		}(),
		nil,
	)

	podIP := "1.1.1.1"
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "connection",
					},
				},
			},
		}
	})

	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		pi := kube.PodIdentifier{
			kube.PodIdentifierAttributeFromConnection(podIP),
		}
		// Pod is in kubernetes namespace "default" but has explicit service.namespace="agent" from annotation
		kp.kc.(*fakeClient).Pods[pi] = &kube.Pod{
			Name:      "test-pod",
			Namespace: "default",
			Attributes: map[string]string{
				"service.namespace": "agent", // from resource.opentelemetry.io/service.namespace annotation
			},
		}
	})

	ctx := client.NewContext(t.Context(), client.Info{
		Addr: &net.IPAddr{
			IP: net.ParseIP(podIP),
		},
	})
	m.testConsume(
		ctx,
		generateTraces(),
		generateMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(res pcommon.Resource) {
		// service.namespace should be "agent" from the annotation, NOT "default" from k8s.namespace.name
		assertResourceHasStringAttribute(t, res, "service.namespace", "agent")
		assertResourceHasStringAttribute(t, res, "k8s.pod.ip", podIP)
	})
}

func TestAddNodeLabels(t *testing.T) {
	m := newMultiTest(
		t,
		func() component.Config {
			cfg := createDefaultConfig().(*Config)
			cfg.Extract.Metadata = []string{}
			cfg.Extract.Labels = []FieldExtractConfig{
				{
					From: kube.MetadataFromNode,
					Key:  "node-label",
				},
			}
			return cfg
		}(),
		nil,
	)

	podIP := "1.1.1.1"
	nodes := map[string]map[string]string{
		"node-1": {
			"nodelabel": "1",
		},
		"node-2": {
			"nodelabel": "2",
		},
	}
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "connection",
					},
				},
			},
		}
	})

	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		pi := kube.PodIdentifier{
			kube.PodIdentifierAttributeFromConnection(podIP),
		}
		kp.kc.(*fakeClient).Pods[pi] = &kube.Pod{Name: "test-2323", NodeName: "node-1"}
		kp.kc.(*fakeClient).Nodes = make(map[string]*kube.Node)
		for ns, labels := range nodes {
			kp.kc.(*fakeClient).Nodes[ns] = &kube.Node{Attributes: labels}
		}
	})

	ctx := client.NewContext(t.Context(), client.Info{
		Addr: &net.IPAddr{
			IP: net.ParseIP(podIP),
		},
	})
	m.testConsume(
		ctx,
		generateTraces(),
		generateMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(res pcommon.Resource) {
		assert.Equal(t, 1, res.Attributes().Len())
		assertResourceHasStringAttribute(t, res, "nodelabel", "1")
	})
}

func TestAddNodeUID(t *testing.T) {
	nodeUID := "asdfasdf-asdfasdf-asdf"
	m := newMultiTest(
		t,
		func() component.Config {
			cfg := createDefaultConfig().(*Config)
			cfg.Extract.Metadata = []string{"k8s.node.uid"}
			cfg.Extract.Labels = []FieldExtractConfig{}
			return cfg
		}(),
		nil,
	)

	podIP := "1.1.1.1"
	nodes := map[string]map[string]string{
		"node-1": {
			"nodelabel": "1",
		},
	}
	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "connection",
					},
				},
			},
		}
	})

	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		pi := kube.PodIdentifier{
			kube.PodIdentifierAttributeFromConnection(podIP),
		}
		kp.kc.(*fakeClient).Pods[pi] = &kube.Pod{Name: "test-2323", NodeName: "node-1"}
		kp.kc.(*fakeClient).Nodes = make(map[string]*kube.Node)
		for ns, labels := range nodes {
			kp.kc.(*fakeClient).Nodes[ns] = &kube.Node{Attributes: labels, NodeUID: nodeUID}
		}
	})

	ctx := client.NewContext(t.Context(), client.Info{
		Addr: &net.IPAddr{
			IP: net.ParseIP(podIP),
		},
	})
	m.testConsume(
		ctx,
		generateTraces(),
		generateMetrics(),
		generateLogs(),
		generateProfiles(),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(res pcommon.Resource) {
		assert.Equal(t, 2, res.Attributes().Len())
		assertResourceHasStringAttribute(t, res, "k8s.node.uid", nodeUID)
		assertResourceHasStringAttribute(t, res, "nodelabel", "1")
	})
}

func TestProcessorAddContainerAttributes(t *testing.T) {
	tests := []struct {
		name         string
		op           func(kp *kubernetesprocessor)
		resourceGens []generateResourceFunc
		wantAttrs    map[string]any
	}{
		{
			name: "all-by-name",
			op: func(kp *kubernetesprocessor) {
				kp.podAssociations = []kube.Association{
					{
						Sources: []kube.AssociationSource{
							{
								From: "resource_attribute",
								Name: "k8s.pod.uid",
							},
						},
					},
				}
				kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "19f651bc-73e4-410f-b3e9-f0241679d3b8")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								Name:              "app",
								ImageName:         "test/app",
								ImageTags:         []string{"1.0.1"},
								ServiceInstanceID: "instance-1",
								ServiceVersion:    "1.0.1",
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPodUID("19f651bc-73e4-410f-b3e9-f0241679d3b8"),
				withContainerName("app"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.uid":          "19f651bc-73e4-410f-b3e9-f0241679d3b8",
				"k8s.container.name":   "app",
				"container.image.name": "test/app",
				"container.image.tags": []string{"1.0.1"},
				"service.instance.id":  "instance-1",
				"service.version":      "1.0.1",
			},
		},
		{
			name: "all-by-id",
			op: func(kp *kubernetesprocessor) {
				kp.podAssociations = []kube.Association{
					{
						Sources: []kube.AssociationSource{
							{
								From: "resource_attribute",
								Name: "k8s.pod.uid",
							},
						},
					},
				}
				kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "19f651bc-73e4-410f-b3e9-f0241679d3b8")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByID: map[string]*kube.Container{
							"767dc30d4fece77038e8ec2585a33471944d0b754659af7aa7e101181418f0dd": {
								Name:      "app",
								ImageName: "test/app",
								ImageTags: []string{"1.0.1"},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPodUID("19f651bc-73e4-410f-b3e9-f0241679d3b8"),
				withContainerID("767dc30d4fece77038e8ec2585a33471944d0b754659af7aa7e101181418f0dd"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.uid":          "19f651bc-73e4-410f-b3e9-f0241679d3b8",
				"container.id":         "767dc30d4fece77038e8ec2585a33471944d0b754659af7aa7e101181418f0dd",
				"k8s.container.name":   "app",
				"container.image.name": "test/app",
				"container.image.tags": []string{"1.0.1"},
			},
		},
		{
			name: "automatic-explicit-values-win",
			op: func(kp *kubernetesprocessor) {
				kp.podAssociations = []kube.Association{
					{
						Sources: []kube.AssociationSource{
							{
								From: "resource_attribute",
								Name: "k8s.pod.uid",
							},
						},
					},
				}
				kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "19f651bc-73e4-410f-b3e9-f0241679d3b8")] = &kube.Pod{
					Attributes: map[string]string{
						"service.instance.id": "explicit-instance",
						"service.version":     "explicit-version",
						"service.name":        "explicit-name",
						"service.namespace":   "explicit-ns",
					},
					Containers: kube.PodContainers{
						ByID: map[string]*kube.Container{
							"767dc30d4fece77038e8ec2585a33471944d0b754659af7aa7e101181418f0dd": {
								Name:              "app",
								ImageName:         "test/app",
								ImageTags:         []string{"1.0.1"},
								ServiceInstanceID: "instance-1",
								ServiceVersion:    "version-1",
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPodUID("19f651bc-73e4-410f-b3e9-f0241679d3b8"),
				withContainerID("767dc30d4fece77038e8ec2585a33471944d0b754659af7aa7e101181418f0dd"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.uid":          "19f651bc-73e4-410f-b3e9-f0241679d3b8",
				"container.id":         "767dc30d4fece77038e8ec2585a33471944d0b754659af7aa7e101181418f0dd",
				"k8s.container.name":   "app",
				"container.image.name": "test/app",
				"container.image.tags": []string{"1.0.1"},
				"service.instance.id":  "explicit-instance",
				"service.version":      "explicit-version",
				"service.name":         "explicit-name",
				"service.namespace":    "explicit-ns",
			},
		},
		{
			name: "image-only",
			op: func(kp *kubernetesprocessor) {
				kp.podAssociations = []kube.Association{
					{
						Sources: []kube.AssociationSource{
							{
								From: "resource_attribute",
								Name: "k8s.pod.uid",
							},
						},
					},
				}
				kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "19f651bc-73e4-410f-b3e9-f0241679d3b8")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								ImageName: "test/app",
								ImageTags: []string{"1.0.1"},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPodUID("19f651bc-73e4-410f-b3e9-f0241679d3b8"),
				withContainerName("app"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.uid":          "19f651bc-73e4-410f-b3e9-f0241679d3b8",
				"k8s.container.name":   "app",
				"container.image.name": "test/app",
				"container.image.tags": []string{"1.0.1"},
			},
		},
		{
			name: "container-id-with-runid",
			op: func(kp *kubernetesprocessor) {
				kp.kc.(*fakeClient).Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								Statuses: map[int]kube.ContainerStatus{
									0: {ContainerID: "fcd58c97330c1dc6615bd520031f6a703a7317cd92adc96013c4dd57daad0b5f"},
									1: {ContainerID: "6a7f1a598b5dafec9c193f8f8d63f6e5839b8b0acd2fe780f94285e26c05580e"},
									2: {ContainerID: "5ba4e0e5a5eb1f37bc6e7fc76495914400a3ee309d8828d16407e4b3d5410848"},
								},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPassthroughIP("1.1.1.1"),
				withContainerName("app"),
				withContainerRunID("1"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.ip":                  "1.1.1.1",
				"k8s.container.name":          "app",
				"k8s.container.restart_count": "1",
				"container.id":                "6a7f1a598b5dafec9c193f8f8d63f6e5839b8b0acd2fe780f94285e26c05580e",
			},
		},
		{
			name: "container-id-latest",
			op: func(kp *kubernetesprocessor) {
				kp.kc.(*fakeClient).Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								Statuses: map[int]kube.ContainerStatus{
									0: {ContainerID: "fcd58c97330c1dc6615bd520031f6a703a7317cd92adc96013c4dd57daad0b5f"},
									1: {ContainerID: "6a7f1a598b5dafec9c193f8f8d63f6e5839b8b0acd2fe780f94285e26c05580e"},
									2: {ContainerID: "5ba4e0e5a5eb1f37bc6e7fc76495914400a3ee309d8828d16407e4b3d5410848"},
								},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPassthroughIP("1.1.1.1"),
				withContainerName("app"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.ip":         "1.1.1.1",
				"k8s.container.name": "app",
				"container.id":       "5ba4e0e5a5eb1f37bc6e7fc76495914400a3ee309d8828d16407e4b3d5410848",
			},
		},
		{
			name: "container-repo-digests",
			op: func(kp *kubernetesprocessor) {
				kp.kc.(*fakeClient).Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								Statuses: map[int]kube.ContainerStatus{
									2: {ImageRepoDigest: "docker.io/otel/collector:1.2.3@sha256:deadbeef02"},
								},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPassthroughIP("1.1.1.1"),
				withContainerName("app"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.ip":                   "1.1.1.1",
				"k8s.container.name":           "app",
				"container.image.repo_digests": []string{"docker.io/otel/collector:1.2.3@sha256:deadbeef02"},
			},
		},
		{
			name: "container-name-mismatch",
			op: func(kp *kubernetesprocessor) {
				kp.kc.(*fakeClient).Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								ImageName: "test/app",
								ImageTag:  "1.0.1",
								Statuses: map[int]kube.ContainerStatus{
									0: {ContainerID: "fcd58c97330c1dc6615bd520031f6a703a7317cd92adc96013c4dd57daad0b5f"},
								},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPassthroughIP("1.1.1.1"),
				withContainerName("new-app"),
				withContainerRunID("0"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.ip":                  "1.1.1.1",
				"k8s.container.name":          "new-app",
				"k8s.container.restart_count": "0",
			},
		},
		{
			name: "container-run-id-mismatch",
			op: func(kp *kubernetesprocessor) {
				kp.kc.(*fakeClient).Pods[newPodIdentifier("connection", "k8s.pod.ip", "1.1.1.1")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								ImageName: "test/app",
								Statuses: map[int]kube.ContainerStatus{
									0: {ContainerID: "fcd58c97330c1dc6615bd520031f6a703a7317cd92adc96013c4dd57daad0b5f"},
								},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPassthroughIP("1.1.1.1"),
				withContainerName("app"),
				withContainerRunID("1"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.ip":                  "1.1.1.1",
				"k8s.container.name":          "app",
				"k8s.container.restart_count": "1",
				"container.image.name":        "test/app",
			},
		},
		{
			name: "fall back to only container",
			op: func(kp *kubernetesprocessor) {
				kp.podAssociations = []kube.Association{
					{
						Sources: []kube.AssociationSource{
							{
								From: "resource_attribute",
								Name: "k8s.pod.uid",
							},
						},
					},
				}
				kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "19f651bc-73e4-410f-b3e9-f0241679d3b8")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								Name:      "app",
								ImageName: "test/app",
								ImageTags: []string{"1.0.1"},
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPodUID("19f651bc-73e4-410f-b3e9-f0241679d3b8"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.uid":          "19f651bc-73e4-410f-b3e9-f0241679d3b8",
				"k8s.container.name":   "app",
				"container.image.name": "test/app",
				"container.image.tags": []string{"1.0.1"},
			},
		},
		{
			name: "multiple containers in the pod - do not fall back to any container",
			op: func(kp *kubernetesprocessor) {
				kp.podAssociations = []kube.Association{
					{
						Sources: []kube.AssociationSource{
							{
								From: "resource_attribute",
								Name: "k8s.pod.uid",
							},
						},
					},
				}
				kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", "19f651bc-73e4-410f-b3e9-f0241679d3b8")] = &kube.Pod{
					Containers: kube.PodContainers{
						ByName: map[string]*kube.Container{
							"app": {
								Name:      "app",
								ImageName: "test/app",
								ImageTag:  "1.0.1",
							},
							"app2": {
								Name:      "app2",
								ImageName: "test/app",
								ImageTag:  "1.0.1",
							},
						},
					},
				}
			},
			resourceGens: []generateResourceFunc{
				withPodUID("19f651bc-73e4-410f-b3e9-f0241679d3b8"),
			},
			wantAttrs: map[string]any{
				"k8s.pod.uid": "19f651bc-73e4-410f-b3e9-f0241679d3b8",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newMultiTest(
				t,
				NewFactory().CreateDefaultConfig(),
				nil,
				withExtractMetadata(
					"service.namespace",
					"service.name",
					"service.version",
					"service.instance.id",
				),
			)
			m.kubernetesProcessorOperation(tt.op)
			m.testConsume(t.Context(),
				generateTraces(tt.resourceGens...),
				generateMetrics(tt.resourceGens...),
				generateLogs(tt.resourceGens...),
				generateProfiles(tt.resourceGens...),
				nil,
			)

			m.assertBatchesLen(1)
			m.assertResource(0, func(r pcommon.Resource) {
				require.Len(t, r.Attributes().AsRaw(), len(tt.wantAttrs))
				for k, v := range tt.wantAttrs {
					switch val := v.(type) {
					case string:
						assertResourceHasStringAttribute(t, r, k, val)
					case []string:
						assertResourceHasStringSlice(t, r, k, val)
					}
				}
			})
		})
	}
}

func TestProcessorAddContainerAttributesV1Gates(t *testing.T) {
	podUID := "19f651bc-73e4-410f-b3e9-f0241679d3b8"
	setupPod := func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{{
			Sources: []kube.AssociationSource{{From: "resource_attribute", Name: "k8s.pod.uid"}},
		}}
		kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", podUID)] = &kube.Pod{
			Containers: kube.PodContainers{
				ByName: map[string]*kube.Container{
					"app": {Name: "app", ImageTags: []string{"1.0.1"}},
				},
			},
		}
	}

	t.Run("v1-only-emits-slice", func(t *testing.T) {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
		defer func() {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), false))
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
		}()

		m := newMultiTest(t, NewFactory().CreateDefaultConfig(), nil,
			withExtractMetadata("container.image.tags"),
		)
		m.kubernetesProcessorOperation(setupPod)
		m.testConsume(t.Context(),
			generateTraces(withPodUID(podUID), withContainerName("app")),
			generateMetrics(withPodUID(podUID), withContainerName("app")),
			generateLogs(withPodUID(podUID), withContainerName("app")),
			generateProfiles(withPodUID(podUID), withContainerName("app")),
			nil,
		)

		m.assertBatchesLen(1)
		m.assertResource(0, func(r pcommon.Resource) {
			assertResourceHasStringSlice(t, r, "container.image.tags", []string{"1.0.1"})
			_, found := r.Attributes().Get(containerImageTag)
			assert.False(t, found, "container.image.tag should not be set when DontEmitV0K8sConventions is enabled")
		})
	})

	t.Run("v1-respects-preexisting-tags", func(t *testing.T) {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
		defer func() {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), false))
		}()

		m := newMultiTest(t, NewFactory().CreateDefaultConfig(), nil,
			withExtractMetadata("container.image.tags"),
		)
		m.kubernetesProcessorOperation(setupPod)
		m.testConsume(t.Context(),
			generateTraces(withPodUID(podUID), withContainerName("app"), withContainerImageTags([]string{"preexisting"})),
			generateMetrics(withPodUID(podUID), withContainerName("app"), withContainerImageTags([]string{"preexisting"})),
			generateLogs(withPodUID(podUID), withContainerName("app"), withContainerImageTags([]string{"preexisting"})),
			generateProfiles(withPodUID(podUID), withContainerName("app"), withContainerImageTags([]string{"preexisting"})),
			nil,
		)

		m.assertBatchesLen(1)
		m.assertResource(0, func(r pcommon.Resource) {
			assertResourceHasStringSlice(t, r, "container.image.tags", []string{"preexisting"})
		})
	})

	t.Run("both-schemas-emit-string-and-slice", func(t *testing.T) {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
		defer func() {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
		}()

		m := newMultiTest(t, NewFactory().CreateDefaultConfig(), nil,
			withExtractMetadata(containerImageTag, "container.image.tags"),
		)
		m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
			kp.podAssociations = []kube.Association{{
				Sources: []kube.AssociationSource{{From: "resource_attribute", Name: "k8s.pod.uid"}},
			}}
			kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", podUID)] = &kube.Pod{
				Containers: kube.PodContainers{
					ByName: map[string]*kube.Container{
						"app": {Name: "app", ImageTag: "1.0.1", ImageTags: []string{"1.0.1"}},
					},
				},
			}
		})
		m.testConsume(t.Context(),
			generateTraces(withPodUID(podUID), withContainerName("app")),
			generateMetrics(withPodUID(podUID), withContainerName("app")),
			generateLogs(withPodUID(podUID), withContainerName("app")),
			generateProfiles(withPodUID(podUID), withContainerName("app")),
			nil,
		)

		m.assertBatchesLen(1)
		m.assertResource(0, func(r pcommon.Resource) {
			assertResourceHasStringAttribute(t, r, containerImageTag, "1.0.1")
			assertResourceHasStringSlice(t, r, "container.image.tags", []string{"1.0.1"})
		})
	})
}

func TestProcessorAddContainerAttributesV0Gates(t *testing.T) {
	podUID := "19f651bc-73e4-410f-b3e9-f0241679d3b8"
	setupPod := func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{{
			Sources: []kube.AssociationSource{{From: "resource_attribute", Name: "k8s.pod.uid"}},
		}}
		kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", podUID)] = &kube.Pod{
			Containers: kube.PodContainers{
				ByName: map[string]*kube.Container{
					"app": {Name: "app", ImageTag: "1.0.1"},
				},
			},
		}
	}

	t.Run("v0-emits-string-tag", func(t *testing.T) {
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), false))
		require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), false))
		defer func() {
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate.ID(), true))
			require.NoError(t, featuregate.GlobalRegistry().Set(metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate.ID(), true))
		}()

		m := newMultiTest(t, NewFactory().CreateDefaultConfig(), nil,
			withExtractMetadata(containerImageTag),
		)
		m.kubernetesProcessorOperation(setupPod)
		m.testConsume(t.Context(),
			generateTraces(withPodUID(podUID), withContainerName("app")),
			generateMetrics(withPodUID(podUID), withContainerName("app")),
			generateLogs(withPodUID(podUID), withContainerName("app")),
			generateProfiles(withPodUID(podUID), withContainerName("app")),
			nil,
		)

		m.assertBatchesLen(1)
		m.assertResource(0, func(r pcommon.Resource) {
			assertResourceHasStringAttribute(t, r, containerImageTag, "1.0.1")
			_, found := r.Attributes().Get("container.image.tags")
			assert.False(t, found, "container.image.tags should not be set when EmitV1K8sConventions is disabled")
		})
	})
}

func TestProcessorPicksUpPassthroughPodIp(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
	)

	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.podAssociations = []kube.Association{
			{
				Sources: []kube.AssociationSource{
					{
						From: "resource_attribute",
						Name: "k8s.pod.ip",
					},
				},
			},
		}
		kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.ip", "2.2.2.2")] = &kube.Pod{
			Name: "PodA",
			Attributes: map[string]string{
				"k": "v",
				"1": "2",
			},
		}
	})

	m.testConsume(
		t.Context(),
		generateTraces(withPassthroughIP("2.2.2.2")),
		generateMetrics(withPassthroughIP("2.2.2.2")),
		generateLogs(withPassthroughIP("2.2.2.2")),
		generateProfiles(withPassthroughIP("2.2.2.2")),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResourceAttributesLen(0, 3)

	m.assertResource(0, func(res pcommon.Resource) {
		assertResourceHasStringAttribute(t, res, "k8s.pod.ip", "2.2.2.2")
		assertResourceHasStringAttribute(t, res, "k", "v")
		assertResourceHasStringAttribute(t, res, "1", "2")
	})
}

func TestMetricsProcessorHostname(t *testing.T) {
	next := new(consumertest.MetricsSink)
	var kp *kubernetesprocessor
	p, err := newMetricsProcessor(
		NewFactory().CreateDefaultConfig(),
		next,
		withExtractMetadata("k8s.pod.name"),
		withExtractKubernetesProcessorInto(&kp),
		withExtractMetadata("k8s.pod.ip"),
	)
	require.NoError(t, err)
	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	kc := kp.kc.(*fakeClient)

	// invalid ip should not be used to lookup k8s pod
	kc.Pods[newPodIdentifier("connection", "k8s.pod.ip", "invalid-ip")] = &kube.Pod{
		Name: "PodA",
		Attributes: map[string]string{
			"k":  "v",
			"1":  "2",
			"aa": "b",
		},
	}
	kc.Pods[newPodIdentifier("connection", "k8s.pod.ip", "3.3.3.3")] = &kube.Pod{
		Name: "PodA",
		Attributes: map[string]string{
			"kk": "vv",
		},
	}

	type testCase struct {
		name, hostname string
		expectedAttrs  map[string]string
	}

	testCases := []testCase{
		{
			name:     "invalid IP in hostname",
			hostname: "invalid-ip",
			expectedAttrs: map[string]string{
				"host.name": "invalid-ip",
			},
		},
		{
			name:     "valid IP in hostname",
			hostname: "3.3.3.3",
			expectedAttrs: map[string]string{
				"host.name":  "3.3.3.3",
				"k8s.pod.ip": "3.3.3.3",
				"kk":         "vv",
			},
		},
	}

	for i, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			metrics := generateMetrics(withHostname(tc.hostname))
			assert.NoError(t, p.ConsumeMetrics(t.Context(), metrics))
			require.Len(t, next.AllMetrics(), i+1)

			md := next.AllMetrics()[i]
			require.Equal(t, 1, md.ResourceMetrics().Len())
			res := md.ResourceMetrics().At(0).Resource()
			assert.Equal(t, len(tc.expectedAttrs), res.Attributes().Len())
			for k, v := range tc.expectedAttrs {
				assertResourceHasStringAttribute(t, res, k, v)
			}
		})
	}
}

func TestMetricsProcessorHostnameWithPodAssociation(t *testing.T) {
	next := new(consumertest.MetricsSink)
	var kp *kubernetesprocessor
	p, err := newMetricsProcessor(
		NewFactory().CreateDefaultConfig(),
		next,
		withExtractMetadata("k8s.pod.name"),
		withExtractKubernetesProcessorInto(&kp),
	)
	require.NoError(t, err)
	err = p.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)
	kc := kp.kc.(*fakeClient)
	kp.podAssociations = []kube.Association{
		{
			Sources: []kube.AssociationSource{
				{
					From: "resource_attribute",
					Name: "host.name",
				},
			},
		},
	}

	kc.Pods[newPodIdentifier("resource_attribute", "host.name", "invalid-ip")] = &kube.Pod{
		Name: "PodA",
		Attributes: map[string]string{
			"k":  "v",
			"1":  "2",
			"aa": "b",
		},
	}
	kc.Pods[newPodIdentifier("resource_attribute", "host.name", "3.3.3.3")] = &kube.Pod{
		Name: "PodA",
		Attributes: map[string]string{
			"kk": "vv",
		},
	}

	type testCase struct {
		name, hostname string
		expectedAttrs  map[string]string
	}

	testCases := []testCase{
		{
			name:     "invalid IP in hostname",
			hostname: "invalid-ip",
			expectedAttrs: map[string]string{
				"host.name": "invalid-ip",
			},
		},
		{
			name:     "valid IP in hostname",
			hostname: "3.3.3.3",
			expectedAttrs: map[string]string{
				"host.name": "3.3.3.3",
				"kk":        "vv",
			},
		},
	}

	for i, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			metrics := generateMetrics(withHostname(tc.hostname))
			assert.NoError(t, p.ConsumeMetrics(t.Context(), metrics))
			require.Len(t, next.AllMetrics(), i+1)

			md := next.AllMetrics()[i]
			require.Equal(t, 1, md.ResourceMetrics().Len())
			res := md.ResourceMetrics().At(0).Resource()
			assert.Equal(t, len(tc.expectedAttrs), res.Attributes().Len())
			for k, v := range tc.expectedAttrs {
				assertResourceHasStringAttribute(t, res, k, v)
			}
		})
	}
}

func TestPassthroughStart(t *testing.T) {
	next := new(consumertest.TracesSink)
	opts := []option{withPassthrough()}

	p, err := newTracesProcessor(
		NewFactory().CreateDefaultConfig(),
		next,
		opts...,
	)
	require.NoError(t, err)

	// Just make sure this doesn't fail when Passthrough is enabled
	assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	assert.NoError(t, p.Shutdown(t.Context()))
}

func TestRealClient(t *testing.T) {
	newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		func(err error) {
			require.EqualError(t, err, "unable to load k8s config, KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT must be defined")
		},
		withKubeClientProvider(kubeClientProvider),
		withAPIConfig(k8sconfig.APIConfig{AuthType: "none"}),
	)
}

func TestCapabilities(t *testing.T) {
	p, err := newTracesProcessor(
		NewFactory().CreateDefaultConfig(),
		consumertest.NewNop(),
		nil,
	)
	assert.NoError(t, err)
	caps := p.Capabilities()
	assert.True(t, caps.MutatesData)
}

func TestStartStop(t *testing.T) {
	var kp *kubernetesprocessor
	p, err := newTracesProcessor(
		NewFactory().CreateDefaultConfig(),
		consumertest.NewNop(),
		withExtractKubernetesProcessorInto(&kp),
	)
	require.NoError(t, err)

	assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))
	assert.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

	assert.NotNil(t, kp)
	kc := kp.kc.(*fakeClient)
	controller := kc.Informer.GetController().(*kube.FakeController)

	assert.False(t, controller.HasStopped())
	assert.NoError(t, p.Shutdown(t.Context()))
	time.Sleep(time.Millisecond * 500)
	assert.True(t, controller.HasStopped())
}

// TestLifecycleWithValidConfiguration tests the component's initialization with a valid configuration
// and ensures proper context propagation for all signal types (traces, metrics, logs, profiles)
func TestLifecycleWithValidConfiguration(t *testing.T) {
	tests := []struct {
		name           string
		configModifier func(*Config)
	}{
		{
			name: "default configuration",
			configModifier: func(_ *Config) {
				// Use default config
			},
		},
		{
			name: "with custom metadata extraction",
			configModifier: func(cfg *Config) {
				cfg.Extract.Metadata = []string{
					"k8s.pod.name",
					"k8s.pod.uid",
					"k8s.deployment.name",
					"k8s.namespace.name",
					"k8s.node.name",
					"k8s.pod.start_time",
				}
			},
		},
		{
			name: "with label extraction",
			configModifier: func(cfg *Config) {
				cfg.Extract.Labels = []FieldExtractConfig{
					{
						TagName: "app",
						Key:     "app",
						From:    "pod",
					},
				}
			},
		},
		{
			name: "with annotation extraction",
			configModifier: func(cfg *Config) {
				cfg.Extract.Annotations = []FieldExtractConfig{
					{
						TagName: "version",
						Key:     "version",
						From:    "pod",
					},
				}
			},
		},
		{
			name: "with pod association rules",
			configModifier: func(cfg *Config) {
				cfg.Association = []PodAssociationConfig{
					{
						Sources: []PodAssociationSourceConfig{
							{
								From: "resource_attribute",
								Name: "k8s.pod.ip",
							},
						},
					},
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Test each signal type
			t.Run("traces", func(t *testing.T) {
				cfg := createDefaultConfig().(*Config)
				tt.configModifier(cfg)

				var kp *kubernetesprocessor
				tp, err := newTracesProcessor(
					cfg,
					consumertest.NewNop(),
					withExtractKubernetesProcessorInto(&kp),
				)
				require.NoError(t, err, "failed to create traces processor")
				require.NotNil(t, tp, "traces processor should not be nil")

				// Start the processor
				ctx := t.Context()
				err = tp.Start(ctx, componenttest.NewNopHost())
				require.NoError(t, err, "failed to start traces processor")

				// Verify processor is initialized
				require.NotNil(t, kp, "kubernetes processor should be initialized")
				require.NotNil(t, kp.kc, "kubernetes client should be initialized")

				// Test context propagation by processing traces
				traces := ptrace.NewTraces()
				rs := traces.ResourceSpans().AppendEmpty()
				rs.Resource().Attributes().PutStr("test.key", "test.value")
				spans := rs.ScopeSpans().AppendEmpty().Spans()
				span := spans.AppendEmpty()
				span.SetName("test-span")

				err = tp.ConsumeTraces(ctx, traces)
				require.NoError(t, err, "failed to process traces")
				require.Equal(t, 1, traces.ResourceSpans().Len(), "should have one resource span")

				// Shutdown the processor
				err = tp.Shutdown(ctx)
				require.NoError(t, err, "failed to shutdown traces processor")
			})

			t.Run("metrics", func(t *testing.T) {
				cfg := createDefaultConfig().(*Config)
				tt.configModifier(cfg)

				var kp *kubernetesprocessor
				mp, err := newMetricsProcessor(
					cfg,
					consumertest.NewNop(),
					withExtractKubernetesProcessorInto(&kp),
				)
				require.NoError(t, err, "failed to create metrics processor")
				require.NotNil(t, mp, "metrics processor should not be nil")

				// Start the processor
				ctx := t.Context()
				err = mp.Start(ctx, componenttest.NewNopHost())
				require.NoError(t, err, "failed to start metrics processor")

				// Verify processor is initialized
				require.NotNil(t, kp, "kubernetes processor should be initialized")
				require.NotNil(t, kp.kc, "kubernetes client should be initialized")

				// Test context propagation by processing metrics
				metrics := pmetric.NewMetrics()
				rm := metrics.ResourceMetrics().AppendEmpty()
				rm.Resource().Attributes().PutStr("test.key", "test.value")

				err = mp.ConsumeMetrics(ctx, metrics)
				require.NoError(t, err, "failed to process metrics")
				require.Equal(t, 1, metrics.ResourceMetrics().Len(), "should have one resource metric")

				// Shutdown the processor
				err = mp.Shutdown(ctx)
				require.NoError(t, err, "failed to shutdown metrics processor")
			})

			t.Run("logs", func(t *testing.T) {
				cfg := createDefaultConfig().(*Config)
				tt.configModifier(cfg)

				var kp *kubernetesprocessor
				lp, err := newLogsProcessor(
					cfg,
					consumertest.NewNop(),
					withExtractKubernetesProcessorInto(&kp),
				)
				require.NoError(t, err, "failed to create logs processor")
				require.NotNil(t, lp, "logs processor should not be nil")

				// Start the processor
				ctx := t.Context()
				err = lp.Start(ctx, componenttest.NewNopHost())
				require.NoError(t, err, "failed to start logs processor")

				// Verify processor is initialized
				require.NotNil(t, kp, "kubernetes processor should be initialized")
				require.NotNil(t, kp.kc, "kubernetes client should be initialized")

				// Test context propagation by processing logs
				logs := plog.NewLogs()
				rl := logs.ResourceLogs().AppendEmpty()
				rl.Resource().Attributes().PutStr("test.key", "test.value")

				err = lp.ConsumeLogs(ctx, logs)
				require.NoError(t, err, "failed to process logs")
				require.Equal(t, 1, logs.ResourceLogs().Len(), "should have one resource log")

				// Shutdown the processor
				err = lp.Shutdown(ctx)
				require.NoError(t, err, "failed to shutdown logs processor")
			})

			t.Run("profiles", func(t *testing.T) {
				cfg := createDefaultConfig().(*Config)
				tt.configModifier(cfg)

				var kp *kubernetesprocessor
				pp, err := newProfilesProcessor(
					cfg,
					consumertest.NewNop(),
					withExtractKubernetesProcessorInto(&kp),
				)
				require.NoError(t, err, "failed to create profiles processor")
				require.NotNil(t, pp, "profiles processor should not be nil")

				// Start the processor
				ctx := t.Context()
				err = pp.Start(ctx, componenttest.NewNopHost())
				require.NoError(t, err, "failed to start profiles processor")

				// Verify processor is initialized
				require.NotNil(t, kp, "kubernetes processor should be initialized")
				require.NotNil(t, kp.kc, "kubernetes client should be initialized")

				// Test context propagation by processing profiles
				profiles := pprofile.NewProfiles()
				rp := profiles.ResourceProfiles().AppendEmpty()
				rp.Resource().Attributes().PutStr("test.key", "test.value")

				err = pp.ConsumeProfiles(ctx, profiles)
				require.NoError(t, err, "failed to process profiles")
				require.Equal(t, 1, profiles.ResourceProfiles().Len(), "should have one resource profile")

				// Shutdown the processor
				err = pp.Shutdown(ctx)
				require.NoError(t, err, "failed to shutdown profiles processor")
			})
		})
	}
}

func assertResourceHasStringAttribute(t *testing.T, r pcommon.Resource, k, v string) {
	got, ok := r.Attributes().Get(k)
	require.Truef(t, ok, "resource does not contain attribute %s", k)
	assert.Equal(t, pcommon.ValueTypeStr, got.Type(), "attribute %s is not of type string", k)
	assert.Equal(t, v, got.Str(), "attribute %s is not equal to %s", k, v)
}

func assertResourceHasStringSlice(t *testing.T, r pcommon.Resource, k string, v []string) {
	got, ok := r.Attributes().Get(k)
	require.Truef(t, ok, "resource does not contain attribute %s", k)
	assert.Equal(t, pcommon.ValueTypeSlice, got.Type(), "attribute %s is not of type slice", k)
	slice := got.Slice()
	for i := 0; i < slice.Len(); i++ {
		assert.Equal(t, pcommon.ValueTypeStr, slice.At(i).Type())
		assert.Equal(t, v[i], slice.At(i).AsString(), "attribute %s[%d] is not equal to %s", k, i, v[i])
	}
}

func Test_intFromAttribute(t *testing.T) {
	tests := []struct {
		name    string
		attrVal pcommon.Value
		wantInt int
		wantErr bool
	}{
		{
			name:    "wrong-type",
			attrVal: pcommon.NewValueBool(true),
			wantInt: 0,
			wantErr: true,
		},
		{
			name:    "wrong-string-number",
			attrVal: pcommon.NewValueStr("NaN"),
			wantInt: 0,
			wantErr: true,
		},
		{
			name:    "valid-string-number",
			attrVal: pcommon.NewValueStr("3"),
			wantInt: 3,
			wantErr: false,
		},
		{
			name:    "valid-int-number",
			attrVal: pcommon.NewValueInt(1),
			wantInt: 1,
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := intFromAttribute(tt.attrVal)
			assert.Equal(t, tt.wantInt, got)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

var _ componentstatus.Reporter = (*nopHost)(nil)

type nopHost struct {
	reportFunc func(event *componentstatus.Event)
}

func (*nopHost) GetExtensions() map[component.ID]component.Component {
	return nil
}

func (nh *nopHost) Report(event *componentstatus.Event) {
	nh.reportFunc(event)
}

func Test_setResourceAttribute(t *testing.T) {
	tests := []struct {
		name       string
		attributes func() pcommon.Map
		key        string
		val        string
		wantAttrs  func() pcommon.Map
	}{
		{
			name:       "attribute not present - add value",
			attributes: pcommon.NewMap,
			key:        "foo",
			val:        "bar",
			wantAttrs: func() pcommon.Map {
				m := pcommon.NewMap()
				m.PutStr("foo", "bar")
				return m
			},
		},
		{
			name: "attribute present with non-empty value - do not overwrite value",
			attributes: func() pcommon.Map {
				m := pcommon.NewMap()
				m.PutStr("foo", "bar")
				return m
			},
			key: "foo",
			val: "baz",
			wantAttrs: func() pcommon.Map {
				m := pcommon.NewMap()
				m.PutStr("foo", "bar")
				return m
			},
		},
		{
			name: "attribute present with empty value - set value",
			attributes: func() pcommon.Map {
				m := pcommon.NewMap()
				m.PutStr("foo", "")
				return m
			},
			key: "foo",
			val: "bar",
			wantAttrs: func() pcommon.Map {
				m := pcommon.NewMap()
				m.PutStr("foo", "bar")
				return m
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := tt.attributes()
			setResourceAttribute(attrs, tt.key, tt.val)
			require.Equal(t, tt.wantAttrs(), attrs)
		})
	}
}

func TestProcessorDoesNotSetPodIPWhenNotRequested(t *testing.T) {
	m := newMultiTest(
		t,
		NewFactory().CreateDefaultConfig(),
		nil,
	)

	m.kubernetesProcessorOperation(func(kp *kubernetesprocessor) {
		kp.kc.(*fakeClient).Pods[newPodIdentifier("connection", "k8s.pod.name", "jw-pod")] = &kube.Pod{}
	})

	ctx := client.NewContext(t.Context(), client.Info{
		Addr: &net.IPAddr{
			IP: net.IPv4(0, 0, 0, 0),
		},
	})

	addPodName := func(res pcommon.Resource) {
		res.Attributes().PutStr("k8s.pod.name", "jw-pod")
	}

	m.testConsume(
		ctx,
		generateTraces(addPodName),
		generateMetrics(addPodName),
		generateLogs(addPodName),
		generateProfiles(addPodName),
		func(err error) {
			assert.NoError(t, err)
		},
	)

	m.assertBatchesLen(1)
	m.assertResourceObjectLen(0)
	m.assertResource(0, func(res pcommon.Resource) {
		assert.Equal(t, 1, res.Attributes().Len()) // only k8s.pod.name
		assertResourceHasStringAttribute(t, res, "k8s.pod.name", "jw-pod")
	})
}

func TestGetAttributesForPodsDeployment(t *testing.T) {
	kc := &fakeClient{
		Deployments: map[string]*kube.Deployment{
			"deployment-123": {
				Name: "test-deployment",
				UID:  "deployment-123",
				Attributes: map[string]string{
					"k8s.deployment.name": "test-deployment",
					"k8s.deployment.uid":  "deployment-123",
				},
			},
		},
	}

	p := &kubernetesprocessor{
		kc: kc,
	}

	// Test getting attributes for existing deployment
	attrs := p.getAttributesForPodsDeployment("deployment-123")
	assert.NotNil(t, attrs)
	assert.Equal(t, "test-deployment", attrs["k8s.deployment.name"])
	assert.Equal(t, "deployment-123", attrs["k8s.deployment.uid"])

	// Test getting attributes for non-existent deployment
	attrs = p.getAttributesForPodsDeployment("non-existent")
	assert.Nil(t, attrs)
}

func TestGetAttributesForPodsStatefulSet(t *testing.T) {
	kc := &fakeClient{
		StatefulSets: map[string]*kube.StatefulSet{
			"statefulset-456": {
				Name: "test-statefulset",
				UID:  "statefulset-456",
				Attributes: map[string]string{
					"k8s.statefulset.name": "test-statefulset",
					"k8s.statefulset.uid":  "statefulset-456",
				},
			},
		},
	}

	p := &kubernetesprocessor{
		kc: kc,
	}

	// Test getting attributes for existing statefulset
	attrs := p.getAttributesForPodsStatefulSet("statefulset-456")
	assert.NotNil(t, attrs)
	assert.Equal(t, "test-statefulset", attrs["k8s.statefulset.name"])
	assert.Equal(t, "statefulset-456", attrs["k8s.statefulset.uid"])

	// Test getting attributes for non-existent statefulset
	attrs = p.getAttributesForPodsStatefulSet("non-existent")
	assert.Nil(t, attrs)
}

func TestGetAttributesForPodsDaemonSet(t *testing.T) {
	kc := &fakeClient{
		DaemonSets: map[string]*kube.DaemonSet{
			"daemonset-789": {
				Name: "test-daemonset",
				UID:  "daemonset-789",
				Attributes: map[string]string{
					"k8s.daemonset.name": "test-daemonset",
					"k8s.daemonset.uid":  "daemonset-789",
				},
			},
		},
	}

	p := &kubernetesprocessor{
		kc: kc,
	}

	// Test getting attributes for existing daemonset
	attrs := p.getAttributesForPodsDaemonSet("daemonset-789")
	assert.NotNil(t, attrs)
	assert.Equal(t, "test-daemonset", attrs["k8s.daemonset.name"])
	assert.Equal(t, "daemonset-789", attrs["k8s.daemonset.uid"])

	// Test getting attributes for non-existent daemonset
	attrs = p.getAttributesForPodsDaemonSet("non-existent")
	assert.Nil(t, attrs)
}

func TestGetAttributesForPodsReplicaSet(t *testing.T) {
	kc := &fakeClient{
		ReplicaSets: map[string]*kube.ReplicaSet{
			"replicaset-789": {
				Name: "test-replicaset",
				UID:  "replicaset-789",
				Attributes: map[string]string{
					"k8s.replicaset.name": "test-replicaset",
					"k8s.replicaset.uid":  "replicaset-789",
				},
			},
		},
	}

	p := &kubernetesprocessor{
		kc: kc,
	}

	// Test getting attributes for existing replicaset
	attrs := p.getAttributesForPodsReplicaSet("replicaset-789")
	assert.NotNil(t, attrs)
	assert.Equal(t, "test-replicaset", attrs["k8s.replicaset.name"])
	assert.Equal(t, "replicaset-789", attrs["k8s.replicaset.uid"])

	// Test getting attributes for non-existent replicaset
	attrs = p.getAttributesForPodsReplicaSet("non-existent")
	assert.Nil(t, attrs)
}

func TestGetAttributesForPodsJob(t *testing.T) {
	kc := &fakeClient{
		Jobs: map[string]*kube.Job{
			"job-abc": {
				Name: "test-job",
				UID:  "job-abc",
				Attributes: map[string]string{
					"k8s.job.name": "test-job",
					"k8s.job.uid":  "job-abc",
				},
			},
		},
	}

	p := &kubernetesprocessor{
		kc: kc,
	}

	// Test getting attributes for existing job
	attrs := p.getAttributesForPodsJob("job-abc")
	assert.NotNil(t, attrs)
	assert.Equal(t, "test-job", attrs["k8s.job.name"])
	assert.Equal(t, "job-abc", attrs["k8s.job.uid"])

	// Test getting attributes for non-existent job
	attrs = p.getAttributesForPodsJob("non-existent")
	assert.Nil(t, attrs)
}

func TestGetAttributesForPodsCronJob(t *testing.T) {
	kc := &fakeClient{
		CronJobs: map[string]*kube.CronJob{
			"cronjob-abc": {
				Name: "test-cronjob",
				UID:  "cronjob-abc",
				Attributes: map[string]string{
					"k8s.cronjob.name": "test-cronjob",
					"k8s.cronjob.uid":  "cronjob-abc",
				},
			},
		},
	}

	p := &kubernetesprocessor{
		kc: kc,
	}

	// Test getting attributes for existing cronjob
	attrs := p.getAttributesForPodsCronJob("cronjob-abc")
	assert.NotNil(t, attrs)
	assert.Equal(t, "test-cronjob", attrs["k8s.cronjob.name"])
	assert.Equal(t, "cronjob-abc", attrs["k8s.cronjob.uid"])

	// Test getting attributes for non-existent cronjob
	attrs = p.getAttributesForPodsCronJob("non-existent")
	assert.Nil(t, attrs)
}

func TestGetAttributesForHPA(t *testing.T) {
	kc := &fakeClient{
		HPAs: map[string]*kube.HPA{
			"hpa-abc": {
				Name: "test-hpa",
				UID:  "hpa-abc",
				Attributes: map[string]string{
					"k8s.hpa.label.team": "checkout",
				},
			},
		},
	}

	p := &kubernetesprocessor{
		kc: kc,
	}

	// Test getting attributes for existing hpa
	attrs := p.getAttributesForHPA("hpa-abc")
	assert.NotNil(t, attrs)
	assert.Equal(t, "checkout", attrs["k8s.hpa.label.team"])

	// Test getting attributes for non-existent hpa
	attrs = p.getAttributesForHPA("non-existent")
	assert.Nil(t, attrs)
}

// newTracesProcessorWithSettings is like newTracesProcessor but uses caller-supplied settings,
// allowing tests to inject a telemetry-capturing componenttest.Telemetry.
func newTracesProcessorWithSettings(set processor.Settings, cfg component.Config, next consumer.Traces, options ...option) (processor.Traces, error) {
	options = append(options, withKubeClientProvider(newFakeClient))
	return createTracesProcessorWithOptions(context.Background(), set, cfg, next, options...)
}

// newLogsProcessorWithSettings is like newLogsProcessor but uses caller-supplied settings.
func newLogsProcessorWithSettings(set processor.Settings, cfg component.Config, next consumer.Logs, options ...option) (processor.Logs, error) {
	options = append(options, withKubeClientProvider(newFakeClient))
	return createLogsProcessorWithOptions(context.Background(), set, cfg, next, options...)
}

func TestPodAssociationMetricSuccessAndError(t *testing.T) {
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.Association = []PodAssociationConfig{
		{Sources: []PodAssociationSourceConfig{{From: "resource_attribute", Name: "k8s.pod.uid"}}},
	}

	var kp *kubernetesprocessor
	set := metadatatest.NewSettings(tel)
	next := new(consumertest.TracesSink)
	tp, err := newTracesProcessorWithSettings(set, cfg, next, withExtractKubernetesProcessorInto(&kp))
	require.NoError(t, err)
	require.NoError(t, tp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) }) //nolint:usetesting

	// Seed a known pod into the fake client.
	podUID := "test-pod-uid-abc"
	kp.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", podUID)] = &kube.Pod{
		Attributes: map[string]string{"k8s.pod.name": "my-pod"},
	}

	// Process a trace whose pod IS found → success.
	require.NoError(t, tp.ConsumeTraces(t.Context(), generateTraces(withPodUID(podUID))))
	// Process a trace whose pod is NOT found → error.
	require.NoError(t, tp.ConsumeTraces(t.Context(), generateTraces(withPodUID("unknown-uid"))))

	metadatatest.AssertEqualK8sPodAssociation(t, tel, []metricdata.DataPoint[int64]{
		{
			Value:      1,
			Attributes: attribute.NewSet(attribute.String("status", "success"), attribute.String("pod_identifier", "resource_attribute/k8s.pod.uid"), attribute.String("otelcol.signal", "traces")),
		},
		{
			Value:      1,
			Attributes: attribute.NewSet(attribute.String("status", "error"), attribute.String("pod_identifier", "resource_attribute/k8s.pod.uid"), attribute.String("otelcol.signal", "traces")),
		},
	}, metricdatatest.IgnoreTimestamp())
}

func TestPodAssociationMetricNoIdentifier(t *testing.T) {
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.Association = []PodAssociationConfig{
		{Sources: []PodAssociationSourceConfig{{From: "resource_attribute", Name: "k8s.pod.uid"}}},
	}

	set := metadatatest.NewSettings(tel)
	next := new(consumertest.LogsSink)
	lp, err := newLogsProcessorWithSettings(set, cfg, next)
	require.NoError(t, err)
	require.NoError(t, lp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, lp.Shutdown(context.Background())) }) //nolint:usetesting

	// Process a log with no k8s.pod.uid → no identifier, error status, empty pod_identifier.
	require.NoError(t, lp.ConsumeLogs(t.Context(), generateLogs()))

	metadatatest.AssertEqualK8sPodAssociation(t, tel, []metricdata.DataPoint[int64]{
		{
			Value:      1,
			Attributes: attribute.NewSet(attribute.String("status", "error"), attribute.String("pod_identifier", ""), attribute.String("otelcol.signal", "logs")),
		},
	}, metricdatatest.IgnoreTimestamp())
}

func TestPodAssociationMetricSignalAttribute(t *testing.T) {
	tel := componenttest.NewTelemetry()
	t.Cleanup(func() { require.NoError(t, tel.Shutdown(context.Background())) }) //nolint:usetesting

	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.Association = []PodAssociationConfig{
		{Sources: []PodAssociationSourceConfig{{From: "resource_attribute", Name: "k8s.pod.uid"}}},
	}

	var kpTrace, kpLogs *kubernetesprocessor
	set := metadatatest.NewSettings(tel)

	tp, err := newTracesProcessorWithSettings(set, cfg, new(consumertest.TracesSink), withExtractKubernetesProcessorInto(&kpTrace))
	require.NoError(t, err)
	require.NoError(t, tp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) }) //nolint:usetesting

	lp, err := newLogsProcessorWithSettings(set, cfg, new(consumertest.LogsSink), withExtractKubernetesProcessorInto(&kpLogs))
	require.NoError(t, err)
	require.NoError(t, lp.Start(t.Context(), componenttest.NewNopHost()))
	t.Cleanup(func() { require.NoError(t, lp.Shutdown(context.Background())) }) //nolint:usetesting

	podUID := "signal-test-uid"
	pod := &kube.Pod{Attributes: map[string]string{"k8s.pod.name": "sig-pod"}}
	kpTrace.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", podUID)] = pod
	kpLogs.kc.(*fakeClient).Pods[newPodIdentifier("resource_attribute", "k8s.pod.uid", podUID)] = pod

	require.NoError(t, tp.ConsumeTraces(t.Context(), generateTraces(withPodUID(podUID))))
	require.NoError(t, lp.ConsumeLogs(t.Context(), generateLogs(withPodUID(podUID))))

	metadatatest.AssertEqualK8sPodAssociation(t, tel, []metricdata.DataPoint[int64]{
		{
			Value:      1,
			Attributes: attribute.NewSet(attribute.String("status", "success"), attribute.String("pod_identifier", "resource_attribute/k8s.pod.uid"), attribute.String("otelcol.signal", "logs")),
		},
		{
			Value:      1,
			Attributes: attribute.NewSet(attribute.String("status", "success"), attribute.String("pod_identifier", "resource_attribute/k8s.pod.uid"), attribute.String("otelcol.signal", "traces")),
		},
	}, metricdatatest.IgnoreTimestamp())
}

// setSemconvGates flips both semantic convention feature gates together and
// restores their previous values when the test finishes. The two gates must be
// set as a pair: enabling DontEmitV0K8sConventions without
// EmitV1K8sConventions makes Start fail.
func setSemconvGates(t *testing.T, enabled bool) {
	t.Helper()
	reg := featuregate.GlobalRegistry()
	emitV1 := metadata.ProcessorK8sattributesEmitV1K8sConventionsFeatureGate
	dontEmitV0 := metadata.ProcessorK8sattributesDontEmitV0K8sConventionsFeatureGate

	prevEmitV1, prevDontEmitV0 := emitV1.IsEnabled(), dontEmitV0.IsEnabled()
	require.NoError(t, reg.Set(emitV1.ID(), enabled))
	require.NoError(t, reg.Set(dontEmitV0.ID(), enabled))
	t.Cleanup(func() {
		require.NoError(t, reg.Set(emitV1.ID(), prevEmitV1))
		require.NoError(t, reg.Set(dontEmitV0.ID(), prevDontEmitV0))
	})
}

func TestStartLogsSemconvDeprecationWarnings(t *testing.T) {
	const (
		legacyTagBlocked      = "container.image.tag is configured but will NOT be emitted"
		legacyTagRenamed      = "container.image.tag is being renamed to container.image.tags"
		podLabelsRenamed      = "Pod label extraction attributes are being renamed"
		podAnnotationsRenamed = "Pod annotation extraction attributes are being renamed"
	)

	tests := []struct {
		name string
		// gatesEnabled reflects the state of both semconv gates. They default to
		// enabled, which is what a user of a recent release gets.
		gatesEnabled bool
		extract      ExtractConfig
		wantWarnings []string
	}{
		{
			name:         "legacy image tag is silently dropped when gates are enabled",
			gatesEnabled: true,
			extract:      ExtractConfig{Metadata: []string{"container.image.tag"}},
			wantWarnings: []string{legacyTagBlocked},
		},
		{
			name:         "legacy image tag still emitted when gates are disabled",
			gatesEnabled: false,
			extract:      ExtractConfig{Metadata: []string{"container.image.tag"}},
			wantWarnings: []string{legacyTagRenamed},
		},
		{
			name:         "pod labels when gates are disabled",
			gatesEnabled: false,
			extract: ExtractConfig{
				Metadata: []string{"k8s.pod.name"},
				Labels:   []FieldExtractConfig{{TagName: "l", Key: "app"}},
			},
			wantWarnings: []string{podLabelsRenamed},
		},
		{
			name:         "pod annotations when gates are disabled",
			gatesEnabled: false,
			extract: ExtractConfig{
				Metadata:    []string{"k8s.pod.name"},
				Annotations: []FieldExtractConfig{{TagName: "a", Key: "note"}},
			},
			wantWarnings: []string{podAnnotationsRenamed},
		},
		{
			name:         "legacy image tag and pod labels when gates are disabled",
			gatesEnabled: false,
			extract: ExtractConfig{
				Metadata: []string{"container.image.tag"},
				Labels:   []FieldExtractConfig{{TagName: "l", Key: "app"}},
			},
			wantWarnings: []string{legacyTagRenamed, podLabelsRenamed},
		},
		{
			name:         "pod labels and annotations are not reported when gates are enabled",
			gatesEnabled: true,
			extract: ExtractConfig{
				Metadata:    []string{"k8s.pod.name"},
				Labels:      []FieldExtractConfig{{TagName: "l", Key: "app"}},
				Annotations: []FieldExtractConfig{{TagName: "a", Key: "note"}},
			},
		},
		{
			name:         "stable image tags are not reported",
			gatesEnabled: true,
			extract:      ExtractConfig{Metadata: []string{"container.image.tags"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setSemconvGates(t, tt.gatesEnabled)

			core, observed := observer.New(zapcore.WarnLevel)
			set := processortest.NewNopSettings(metadata.Type)
			set.Logger = zap.New(core)

			cfg := createDefaultConfig().(*Config)
			cfg.Extract = tt.extract

			p, err := createLogsProcessorWithOptions(
				t.Context(), set, cfg, consumertest.NewNop(),
				withKubeClientProvider(newFakeClient),
			)
			require.NoError(t, err)
			require.NoError(t, p.Start(t.Context(), componenttest.NewNopHost()))

			assert.Equal(t, len(tt.wantWarnings), observed.Len(),
				"unexpected warnings: %v", observed.All())
			for _, want := range tt.wantWarnings {
				assert.Equal(t, 1, observed.FilterMessageSnippet(want).Len(),
					"expected a warning containing %q", want)
			}

			assert.NoError(t, p.Shutdown(t.Context()))
		})
	}
}

type failingStartClient struct {
	kube.Client
}

func (*failingStartClient) Start() error {
	return context.DeadlineExceeded
}

func TestStartReturnsCacheSyncErrorWithoutReporting(t *testing.T) {
	kp := &kubernetesprocessor{
		cfg:    NewFactory().CreateDefaultConfig(),
		logger: zap.NewNop(),
		kc:     &failingStartClient{},
	}
	host := &nopHost{reportFunc: func(event *componentstatus.Event) {
		// The host may not be reading the asynchronous error channel until startup completes.
		t.Errorf("unexpected status report during Start: %v", event.Err())
	}}
	require.ErrorIs(t, kp.Start(t.Context(), host), context.DeadlineExceeded)
}
