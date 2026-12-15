// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clusterscraper

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
)

// fakeCluster is a cluster whose member list the test changes. It records the
// scrapers started and stopped for each member endpoint.
type fakeCluster struct {
	mu        sync.Mutex
	members   []Member
	err       error
	failStart map[string]bool
	hang      map[string]bool // endpoint -> scrape blocks until its context ends
	block     map[string]bool // endpoint -> start blocks until its context ends
	blockStop map[string]bool // endpoint -> scraper shutdown blocks until its context ends
	stops     map[string]int  // endpoint -> scraper shutdowns begun
	values    map[string]any  // endpoint -> value of testCtxKey seen when the member was set up
	attempts  map[string]int  // endpoint -> starts begun, blocked ones included
	scrapes   map[string]int  // endpoint -> scrapes begun
	running   map[string]int  // endpoint -> running scrapers
	started   map[string]int  // endpoint -> scrapers started so far
	released  map[string]int  // endpoint -> member shutdown functions run
}

func newFakeCluster(members ...Member) *fakeCluster {
	return &fakeCluster{
		members: members, failStart: map[string]bool{}, hang: map[string]bool{}, block: map[string]bool{},
		blockStop: map[string]bool{}, stops: map[string]int{}, values: map[string]any{},
		attempts: map[string]int{}, scrapes: map[string]int{}, running: map[string]int{}, started: map[string]int{}, released: map[string]int{},
	}
}

func (fc *fakeCluster) set(err error, members ...Member) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.members, fc.err = members, err
}

func (fc *fakeCluster) discover(context.Context) ([]Member, error) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append([]Member(nil), fc.members...), fc.err
}

func (fc *fakeCluster) runningOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.running[endpoint]
}

func (fc *fakeCluster) startedOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.started[endpoint]
}

// testCtxKey is a context key set by tests on the context passed to Start.
type testCtxKey struct{}

func (fc *fakeCluster) valueOn(endpoint string) any {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.values[endpoint]
}

func (fc *fakeCluster) memberScrapers(ctx context.Context, m Member) ([]scraperhelper.ControllerOption, component.ShutdownFunc, error) {
	fc.mu.Lock()
	fc.values[m.Endpoint] = ctx.Value(testCtxKey{})
	fc.mu.Unlock()
	start := func(ctx context.Context, _ component.Host) error {
		fc.mu.Lock()
		fc.attempts[m.Endpoint]++
		block := fc.block[m.Endpoint]
		fc.mu.Unlock()
		if block {
			// A member that accepted the connection but does not finish the handshake.
			<-ctx.Done()
			return ctx.Err()
		}
		fc.mu.Lock()
		defer fc.mu.Unlock()
		if fc.failStart[m.Endpoint] {
			return errors.New("connection refused")
		}
		fc.running[m.Endpoint]++
		fc.started[m.Endpoint]++
		return nil
	}
	shutdown := func(ctx context.Context) error {
		fc.mu.Lock()
		fc.stops[m.Endpoint]++
		blockStop := fc.blockStop[m.Endpoint]
		fc.mu.Unlock()
		var err error
		if blockStop {
			// A member whose connections take long to close.
			<-ctx.Done()
			err = ctx.Err()
		}
		fc.mu.Lock()
		defer fc.mu.Unlock()
		if fc.running[m.Endpoint] > 0 {
			fc.running[m.Endpoint]--
		}
		return err
	}
	ms, err := scraper.NewMetrics(func(ctx context.Context) (pmetric.Metrics, error) {
		fc.mu.Lock()
		fc.scrapes[m.Endpoint]++
		hang := fc.hang[m.Endpoint]
		fc.mu.Unlock()
		if hang {
			// A member that accepted the connection but stopped answering.
			<-ctx.Done()
			return pmetric.NewMetrics(), ctx.Err()
		}
		md := pmetric.NewMetrics()
		rm := md.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("member", m.ID)
		rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
		return md, nil
	}, scraper.WithStart(start), scraper.WithShutdown(shutdown))
	if err != nil {
		return nil, nil, err
	}
	release := func(context.Context) error {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		fc.released[m.Endpoint]++
		return nil
	}
	return []scraperhelper.ControllerOption{scraperhelper.AddMetricsScraper(component.MustNewType("member"), ms)}, release, nil
}

// update changes the fake's behavior while the controller runs.
func (fc *fakeCluster) update(f func(fc *fakeCluster)) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	f(fc)
}

func (fc *fakeCluster) stopsOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.stops[endpoint]
}

func (fc *fakeCluster) attemptsOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.attempts[endpoint]
}

func (fc *fakeCluster) scrapesOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.scrapes[endpoint]
}

func (fc *fakeCluster) releasedOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.released[endpoint]
}

func newTestCluster(t *testing.T, fc *fakeCluster, sink *consumertest.MetricsSink) *controller {
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 10 * time.Millisecond
	cfg.InitialDelay = 0
	r, err := NewMetricsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), sink,
		Settings{DiscoverMembers: fc.discover, MemberScrapers: fc.memberScrapers, RefreshInterval: 20 * time.Millisecond})
	require.NoError(t, err)
	return r.(*controller)
}

func reportedMembers(sink *consumertest.MetricsSink) map[string]bool {
	seen := map[string]bool{}
	for _, md := range sink.AllMetrics() {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			if v, ok := md.ResourceMetrics().At(i).Resource().Attributes().Get("member"); ok {
				seen[v.Str()] = true
			}
		}
	}
	return seen
}

func TestClusterControllerScrapesEveryMember(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"}, Member{ID: "c", Endpoint: "c:1"})
	sink := new(consumertest.MetricsSink)
	cc := newTestCluster(t, fc, sink)
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))

	assert.Eventually(t, func() bool {
		seen := reportedMembers(sink)
		return seen["a"] && seen["b"] && seen["c"]
	}, time.Second, 5*time.Millisecond)

	require.NoError(t, cc.Shutdown(t.Context()))
	for _, ep := range []string{"a:1", "b:1", "c:1"} {
		assert.Equal(t, 0, fc.runningOn(ep), "scrapers left running on %s", ep)
		assert.Equal(t, 1, fc.releasedOn(ep), "member resources not released on %s", ep)
	}
}

func TestMemberControllerConfigBoundsScrapes(t *testing.T) {
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 30 * time.Second
	require.Zero(t, cfg.Timeout)

	got := memberControllerConfig(&cfg)
	assert.Equal(t, 30*time.Second, got.Timeout, "no timeout set: a member scrape is bounded by the collection interval")
	assert.Zero(t, cfg.Timeout, "the receiver's own config is not changed")

	cfg.Timeout = 5 * time.Second
	assert.Equal(t, 5*time.Second, memberControllerConfig(&cfg).Timeout, "an explicit timeout is kept")
}

func TestClusterControllerUnblocksAHungMember(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	fc.hang["b:1"] = true
	sink := new(consumertest.MetricsSink)
	cc := newTestCluster(t, fc, sink) // Timeout 0, CollectionInterval 10ms
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))

	// Without a deadline, b's first scrape would never return and b would not
	// be scraped again. With it, b's scrapes time out and the next ones start.
	assert.Eventually(t, func() bool { return fc.scrapesOn("b:1") >= 3 }, 2*time.Second, 5*time.Millisecond)
	assert.Eventually(t, func() bool { return reportedMembers(sink)["a"] }, time.Second, 5*time.Millisecond)
	assert.False(t, reportedMembers(sink)["b"])

	require.NoError(t, cc.Shutdown(t.Context()))
}

func TestClusterControllerAddsAndRemovesMembers(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	cc := newTestCluster(t, fc, new(consumertest.MetricsSink))
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()
	require.Equal(t, 1, fc.runningOn("b:1"))

	fc.set(nil, Member{ID: "a", Endpoint: "a:1"}, Member{ID: "c", Endpoint: "c:1"})
	assert.Eventually(t, func() bool { return fc.runningOn("b:1") == 0 && fc.runningOn("c:1") == 1 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, fc.releasedOn("b:1"))
	assert.Equal(t, 1, fc.startedOn("a:1"), "an unchanged member must not be restarted")
}

func TestClusterControllerReplacesMemberWhenEndpointChanges(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	cc := newTestCluster(t, fc, new(consumertest.MetricsSink))
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	fc.set(nil, Member{ID: "a", Endpoint: "a:2"})
	assert.Eventually(t, func() bool { return fc.runningOn("a:1") == 0 && fc.runningOn("a:2") == 1 }, time.Second, 5*time.Millisecond)
}

func TestClusterControllerKeepsAMemberWhoseReplacementFails(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	sink := new(consumertest.MetricsSink)
	cc := newTestCluster(t, fc, sink)
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	// The member moves to an endpoint that does not accept connections yet.
	fc.update(func(fc *fakeCluster) { fc.failStart["a:2"] = true })
	fc.set(nil, Member{ID: "a", Endpoint: "a:2"})
	assert.Eventually(t, func() bool { return fc.attemptsOn("a:2") >= 2 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, fc.runningOn("a:1"), "the member keeps running at its current endpoint")
	assert.Equal(t, 0, fc.releasedOn("a:1"))
	sink.Reset()
	assert.Eventually(t, func() bool { return reportedMembers(sink)["a"] }, time.Second, 5*time.Millisecond)

	// Once the new endpoint accepts connections, the replacement takes over.
	fc.update(func(fc *fakeCluster) { fc.failStart["a:2"] = false })
	assert.Eventually(t, func() bool { return fc.runningOn("a:2") == 1 && fc.runningOn("a:1") == 0 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, fc.releasedOn("a:1"))
}

func TestClusterControllerKeepsMembersWhenDiscoveryFails(t *testing.T) {
	for name, fail := range map[string]func(*fakeCluster){
		"error": func(fc *fakeCluster) { fc.set(errors.New("seed unreachable")) },
		"empty": func(fc *fakeCluster) { fc.set(nil) },
		"no usable member": func(fc *fakeCluster) {
			fc.set(nil, Member{Endpoint: "a:1"}, Member{Endpoint: "c:1"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
			sink := new(consumertest.MetricsSink)
			cc := newTestCluster(t, fc, sink)
			require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
			defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

			fail(fc)
			time.Sleep(100 * time.Millisecond) // several refreshes
			assert.Equal(t, 1, fc.runningOn("a:1"))
			assert.Equal(t, 1, fc.runningOn("b:1"))

			sink.Reset()
			assert.Eventually(t, func() bool { s := reportedMembers(sink); return s["a"] && s["b"] }, time.Second, 5*time.Millisecond)
		})
	}
}

func TestClusterControllerIsolatesAMemberThatFailsToStart(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	fc.failStart["b:1"] = true
	sink := new(consumertest.MetricsSink)
	cc := newTestCluster(t, fc, sink)
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	assert.Eventually(t, func() bool { return reportedMembers(sink)["a"] }, time.Second, 5*time.Millisecond)
	assert.Positive(t, fc.releasedOn("b:1"), "resources of a member that failed to start must be released")

	fc.mu.Lock()
	fc.failStart["b:1"] = false
	fc.mu.Unlock()
	assert.Eventually(t, func() bool { return reportedMembers(sink)["b"] }, time.Second, 5*time.Millisecond, "member retried at the next refresh")
}

func TestClusterControllerIgnoresMembersWithoutIDOrDuplicated(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "a", Endpoint: "a:2"}, Member{Endpoint: "x:1"})
	cc := newTestCluster(t, fc, new(consumertest.MetricsSink))
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	assert.Equal(t, 1, fc.runningOn("a:1"))
	assert.Equal(t, 0, fc.runningOn("a:2"))
	assert.Equal(t, 0, fc.runningOn("x:1"))
}

func TestSettingsValidation(t *testing.T) {
	cfg := scraperhelper.NewDefaultControllerConfig()
	_, err := NewMetricsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), new(consumertest.MetricsSink), Settings{})
	require.ErrorContains(t, err, "DiscoverMembers must be set")
	require.ErrorContains(t, err, "MemberScrapers must be set")
	require.ErrorContains(t, err, "RefreshInterval must be positive")
}

func TestClusterLogsController(t *testing.T) {
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 10 * time.Millisecond
	cfg.InitialDelay = 0
	sink := new(consumertest.LogsSink)
	discover := func(context.Context) ([]Member, error) {
		return []Member{{ID: "a", Endpoint: "a:1"}, {ID: "b", Endpoint: "b:1"}}, nil
	}
	memberScrapers := func(_ context.Context, m Member) ([]scraperhelper.ControllerOption, component.ShutdownFunc, error) {
		ls, err := scraper.NewLogs(func(context.Context) (plog.Logs, error) {
			ld := plog.NewLogs()
			rl := ld.ResourceLogs().AppendEmpty()
			rl.Resource().Attributes().PutStr("member", m.ID)
			rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("sample")
			return ld, nil
		})
		f := scraper.NewFactory(component.MustNewType("member"), func() component.Config { return struct{}{} },
			scraper.WithLogs(func(context.Context, scraper.Settings, component.Config) (scraper.Logs, error) { return ls, nil }, component.StabilityLevelAlpha))
		return []scraperhelper.ControllerOption{scraperhelper.AddFactoryWithConfig(f, struct{}{})}, nil, err
	}
	r, err := NewLogsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), sink,
		Settings{DiscoverMembers: discover, MemberScrapers: memberScrapers, RefreshInterval: time.Minute})
	require.NoError(t, err)
	require.NoError(t, r.Start(t.Context(), componenttest.NewNopHost()))
	assert.Eventually(t, func() bool {
		seen := map[string]bool{}
		for _, ld := range sink.AllLogs() {
			for i := 0; i < ld.ResourceLogs().Len(); i++ {
				v, _ := ld.ResourceLogs().At(i).Resource().Attributes().Get("member")
				seen[v.Str()] = true
			}
		}
		return seen["a"] && seen["b"]
	}, time.Second, 5*time.Millisecond)
	require.NoError(t, r.Shutdown(t.Context()))
}

func TestClusterControllerBoundsABlockedMemberStart(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"}, Member{ID: "c", Endpoint: "c:1"})
	fc.block["b:1"] = true
	sink := new(consumertest.MetricsSink)
	cc := newTestCluster(t, fc, sink)
	startErr := make(chan error, 1)
	go func() { startErr <- cc.Start(t.Context(), componenttest.NewNopHost()) }()
	select {
	case err := <-startErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Start is blocked by a member that does not finish starting")
	}

	// b's start gives up at its deadline and is retried at later refreshes; a and
	// c start and report whatever order the members are started in.
	assert.Eventually(t, func() bool { return fc.attemptsOn("b:1") >= 2 }, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, fc.runningOn("a:1"))
	assert.Equal(t, 1, fc.runningOn("c:1"))
	assert.Equal(t, 0, fc.startedOn("b:1"))
	assert.Eventually(t, func() bool { s := reportedMembers(sink); return s["a"] && s["c"] && !s["b"] }, time.Second, 5*time.Millisecond)

	require.NoError(t, cc.Shutdown(t.Context()))
	assert.Equal(t, 0, fc.runningOn("a:1"))
	assert.Equal(t, 0, fc.runningOn("c:1"))
	assert.Equal(t, fc.attemptsOn("b:1"), fc.releasedOn("b:1"), "every failed start of b releases its resources")
}

func TestClusterControllerShutdownCancelsABlockedRefresh(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 10 * time.Millisecond
	cfg.InitialDelay = 0
	// With a long refresh interval, a member's start may wait for an hour.
	r, err := NewMetricsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), new(consumertest.MetricsSink),
		Settings{DiscoverMembers: fc.discover, MemberScrapers: fc.memberScrapers, RefreshInterval: time.Hour})
	require.NoError(t, err)
	cc := r.(*controller)
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	require.Equal(t, 1, fc.runningOn("a:1"))

	// A refresh finds b, whose start blocks until its context ends.
	fc.block["b:1"] = true
	fc.set(nil, Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		cc.refresh(cc.lifeCtx)
	}()
	require.Eventually(t, func() bool { return fc.attemptsOn("b:1") == 1 }, 5*time.Second, 5*time.Millisecond)

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- cc.Shutdown(t.Context()) }()
	select {
	case err := <-shutdownErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown is blocked by a member start in progress")
	}
	<-refreshed
	assert.Equal(t, 0, fc.runningOn("a:1"))
	assert.Equal(t, 1, fc.releasedOn("b:1"), "the canceled start of b releases its resources")
}

func TestClusterControllerBoundsABlockedMemberStop(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 10 * time.Millisecond
	cfg.InitialDelay = 0
	cfg.Timeout = 50 * time.Millisecond
	// Refreshes are run by the test; the interval only caps the timeout.
	r, err := NewMetricsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), new(consumertest.MetricsSink),
		Settings{DiscoverMembers: fc.discover, MemberScrapers: fc.memberScrapers, RefreshInterval: time.Hour})
	require.NoError(t, err)
	cc := r.(*controller)
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	require.Equal(t, 1, fc.runningOn("b:1"))

	// b leaves the cluster, and its scrapers do not finish stopping.
	fc.update(func(fc *fakeCluster) { fc.blockStop["b:1"] = true })
	fc.set(nil, Member{ID: "a", Endpoint: "a:1"})
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		cc.refresh(cc.lifeCtx)
	}()
	require.Eventually(t, func() bool { return fc.stopsOn("b:1") == 1 }, 5*time.Second, 5*time.Millisecond)

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- cc.Shutdown(t.Context()) }()
	select {
	case err := <-shutdownErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown is blocked by a member stop in progress")
	}
	<-refreshed
	assert.Equal(t, 0, fc.runningOn("a:1"))
	assert.Equal(t, 0, fc.runningOn("b:1"))
	assert.Equal(t, 1, fc.releasedOn("b:1"), "b's shared resources are released after its scrapers give up stopping")
}

func TestClusterControllerKeepsStartContextValuesForLaterMembers(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	cc := newTestCluster(t, fc, new(consumertest.MetricsSink))
	startCtx, cancel := context.WithCancel(context.WithValue(t.Context(), testCtxKey{}, "from start"))
	require.NoError(t, cc.Start(startCtx, componenttest.NewNopHost()))
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()
	cancel() // the start context may end once Start returns
	assert.Equal(t, "from start", fc.valueOn("a:1"))

	// b joins after Start returned and its context ended.
	fc.set(nil, Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	assert.Eventually(t, func() bool { return fc.runningOn("b:1") == 1 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, "from start", fc.valueOn("b:1"))
}
