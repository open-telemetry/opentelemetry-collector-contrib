// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clusterscraper

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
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
	notReady  map[string]bool // endpoint -> scrapers start, but the Ready check fails
	hung      map[string]int  // endpoint -> hung scrapes begun
	canceled  map[string]int  // endpoint -> hung scrapes that ended because the member stopped
	// stall makes the next scrapes on an endpoint wait for the channel to close,
	// whatever their context, and then return data marked as late.
	stall   map[string]chan struct{}
	stalled map[string]int // endpoint -> stalled scrapes begun
	// holdReady makes the Ready check on an endpoint wait for the channel to
	// close, or for its context to end.
	holdReady map[string]chan struct{}
	held      map[string]int // endpoint -> held Ready checks begun
	// discoveries records when each discovery began.
	discoveries []time.Time
}

func newFakeCluster(members ...Member) *fakeCluster {
	return &fakeCluster{
		members: members, failStart: map[string]bool{}, hang: map[string]bool{}, block: map[string]bool{},
		blockStop: map[string]bool{}, stops: map[string]int{}, values: map[string]any{},
		attempts: map[string]int{}, scrapes: map[string]int{}, running: map[string]int{}, started: map[string]int{}, released: map[string]int{},
		notReady: map[string]bool{}, hung: map[string]int{}, canceled: map[string]int{}, stall: map[string]chan struct{}{}, stalled: map[string]int{},
		holdReady: map[string]chan struct{}{}, held: map[string]int{},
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
	fc.discoveries = append(fc.discoveries, time.Now())
	return append([]Member(nil), fc.members...), fc.err
}

func (fc *fakeCluster) discoveryTimes() []time.Time {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append([]time.Time(nil), fc.discoveries...)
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

func (fc *fakeCluster) memberScrapers(ctx context.Context, m Member) (MemberScrapers[scraper.Metrics], error) {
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
		if hang {
			fc.hung[m.Endpoint]++
		}
		stall := fc.stall[m.Endpoint]
		if stall != nil {
			fc.stalled[m.Endpoint]++
		}
		fc.mu.Unlock()
		if hang {
			// A member that accepted the connection but stopped answering.
			<-ctx.Done()
			if errors.Is(ctx.Err(), context.Canceled) {
				fc.mu.Lock()
				fc.canceled[m.Endpoint]++
				fc.mu.Unlock()
			}
			return pmetric.NewMetrics(), ctx.Err()
		}
		if stall != nil {
			<-stall // a scrape that does not watch its context
		}
		md := pmetric.NewMetrics()
		rm := md.ResourceMetrics().AppendEmpty()
		rm.Resource().Attributes().PutStr("member", m.ID)
		rm.Resource().Attributes().PutStr("endpoint", m.Endpoint)
		rm.Resource().Attributes().PutBool("late", stall != nil)
		rm.ScopeMetrics().AppendEmpty().Metrics().AppendEmpty().SetEmptyGauge().DataPoints().AppendEmpty().SetIntValue(1)
		return md, nil
	}, scraper.WithStart(start), scraper.WithShutdown(shutdown))
	release := func(context.Context) error {
		fc.mu.Lock()
		defer fc.mu.Unlock()
		fc.released[m.Endpoint]++
		return nil
	}
	ready := func(ctx context.Context) error {
		fc.mu.Lock()
		hold := fc.holdReady[m.Endpoint]
		if hold != nil {
			fc.held[m.Endpoint]++
		}
		fc.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		fc.mu.Lock()
		defer fc.mu.Unlock()
		if fc.notReady[m.Endpoint] {
			return errors.New("connection refused")
		}
		return nil
	}
	return MemberScrapers[scraper.Metrics]{
		Type: component.MustNewType("member"), Scrapers: []scraper.Metrics{ms}, Ready: ready, Shutdown: release,
	}, err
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

func (fc *fakeCluster) hungOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.hung[endpoint]
}

func (fc *fakeCluster) canceledOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.canceled[endpoint]
}

func (fc *fakeCluster) heldOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.held[endpoint]
}

func (fc *fakeCluster) stalledOn(endpoint string) int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.stalled[endpoint]
}

func newTestCluster(t *testing.T, fc *fakeCluster, sink *consumertest.MetricsSink) *controller {
	return newTestClusterWith(t, fc, sink, 0, 20*time.Millisecond)
}

// newTestClusterWith returns a controller with the given scrape timeout and
// refresh interval. With a long refresh interval, the test runs the refreshes.
func newTestClusterWith(t *testing.T, fc *fakeCluster, next consumer.Metrics, timeout, refreshInterval time.Duration) *controller {
	return newTestClusterWithSettings(t, fc, next, timeout, refreshInterval, receivertest.NewNopSettings(component.MustNewType("cluster")))
}

// newObservedTestCluster is newTestClusterWith with a logger whose entries,
// debug ones included, the test can read.
func newObservedTestCluster(t *testing.T, fc *fakeCluster, next consumer.Metrics, timeout, refreshInterval time.Duration) (*controller, *observer.ObservedLogs) {
	core, logs := observer.New(zapcore.DebugLevel)
	set := receivertest.NewNopSettings(component.MustNewType("cluster"))
	set.Logger = zap.New(core)
	return newTestClusterWithSettings(t, fc, next, timeout, refreshInterval, set), logs
}

func newTestClusterWithSettings(t *testing.T, fc *fakeCluster, next consumer.Metrics, timeout, refreshInterval time.Duration, set receiver.Settings) *controller {
	cfg := scraperhelper.NewDefaultControllerConfig()
	cfg.CollectionInterval = 10 * time.Millisecond
	cfg.InitialDelay = 0
	cfg.Timeout = timeout
	r, err := NewMetricsController(&cfg, set, next,
		Settings[scraper.Metrics]{DiscoverMembers: fc.discover, MemberScrapers: fc.memberScrapers, RefreshInterval: refreshInterval})
	require.NoError(t, err)
	return r.(*controller)
}

func reportedMembers(sink *consumertest.MetricsSink) map[string]bool {
	return reported(sink, "member")
}

func reportedEndpoints(sink *consumertest.MetricsSink) map[string]bool {
	return reported(sink, "endpoint")
}

// reported returns the values of a resource attribute in the published data.
func reported(sink *consumertest.MetricsSink, attr string) map[string]bool {
	seen := map[string]bool{}
	for _, md := range sink.AllMetrics() {
		for i := 0; i < md.ResourceMetrics().Len(); i++ {
			if v, ok := md.ResourceMetrics().At(i).Resource().Attributes().Get(attr); ok {
				seen[v.AsString()] = true
			}
		}
	}
	return seen
}

// runRefresh runs one refresh in the background and returns a channel closed
// when it ends.
func runRefresh(cc *controller) <-chan struct{} {
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		cc.refresh(cc.lifeCtx)
	}()
	return refreshed
}

// startCluster starts cc and waits for its first refresh, which Start runs in
// the background.
func startCluster(ctx context.Context, t *testing.T, cc *controller) {
	t.Helper()
	require.NoError(t, cc.Start(ctx, componenttest.NewNopHost()))
	require.Eventually(t, func() bool { return cc.refreshes.Load() >= 1 }, 5*time.Second, time.Millisecond, "first refresh")
}

// requireWithin fails the test if done is not closed within 5s.
func requireWithin(t *testing.T, done <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(msg)
	}
}

func TestClusterControllerScrapesEveryMember(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"}, Member{ID: "c", Endpoint: "c:1"})
	sink := new(consumertest.MetricsSink)
	cc := newTestCluster(t, fc, sink)
	startCluster(t.Context(), t, cc)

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

	cfg.Timeout = -1
	assert.Equal(t, 30*time.Second, memberControllerConfig(&cfg).Timeout,
		"a negative timeout counts as not set, rather than leaving member scrapes without a deadline")

	cfg.Timeout = 5 * time.Second
	assert.Equal(t, 5*time.Second, memberControllerConfig(&cfg).Timeout, "an explicit timeout is kept")
}

func TestClusterControllerUnblocksAHungMember(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	fc.hang["b:1"] = true
	sink := new(consumertest.MetricsSink)
	cc := newTestCluster(t, fc, sink) // Timeout 0, CollectionInterval 10ms
	startCluster(t.Context(), t, cc)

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
	startCluster(t.Context(), t, cc)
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
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	fc.set(nil, Member{ID: "a", Endpoint: "a:2"})
	assert.Eventually(t, func() bool { return fc.runningOn("a:1") == 0 && fc.runningOn("a:2") == 1 }, time.Second, 5*time.Millisecond)
}

func TestClusterControllerKeepsAMemberWhoseReplacementFails(t *testing.T) {
	for name, fail := range map[string]func(fc *fakeCluster, broken bool){
		// The new endpoint does not accept connections yet.
		"start fails": func(fc *fakeCluster, broken bool) { fc.failStart["a:2"] = broken },
		// The scrapers start without connecting, as a connection pool does, so
		// only the Ready check finds out.
		"not ready": func(fc *fakeCluster, broken bool) { fc.notReady["a:2"] = broken },
	} {
		t.Run(name, func(t *testing.T) {
			fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
			sink := new(consumertest.MetricsSink)
			cc := newTestCluster(t, fc, sink)
			startCluster(t.Context(), t, cc)
			defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

			fc.update(func(fc *fakeCluster) { fail(fc, true) })
			fc.set(nil, Member{ID: "a", Endpoint: "a:2"})
			assert.Eventually(t, func() bool { return fc.attemptsOn("a:2") >= 2 }, time.Second, 5*time.Millisecond)
			assert.Equal(t, 1, fc.runningOn("a:1"), "the member keeps running at its current endpoint")
			assert.Equal(t, 0, fc.releasedOn("a:1"))
			assert.Eventually(t, func() bool { return fc.releasedOn("a:2") >= 2 }, time.Second, 5*time.Millisecond,
				"every failed replacement releases its resources")
			sink.Reset()
			assert.Eventually(t, func() bool { return reportedEndpoints(sink)["a:1"] }, time.Second, 5*time.Millisecond)
			assert.False(t, reportedEndpoints(sink)["a:2"], "a replacement that is not ready publishes nothing")

			// Once the new endpoint answers, the replacement takes over.
			fc.update(func(fc *fakeCluster) { fail(fc, false) })
			assert.Eventually(t, func() bool { return fc.runningOn("a:2") == 1 && fc.runningOn("a:1") == 0 }, time.Second, 5*time.Millisecond)
			assert.Equal(t, 1, fc.releasedOn("a:1"))
			assert.Eventually(t, func() bool { return reportedEndpoints(sink)["a:2"] }, time.Second, 5*time.Millisecond)
		})
	}
}

func TestClusterControllerHandsOffToOneWriter(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	sink := new(consumertest.MetricsSink)
	cc := newTestClusterWith(t, fc, sink, 0, time.Hour)
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()
	require.Eventually(t, func() bool { return reportedEndpoints(sink)["a:1"] }, time.Second, 5*time.Millisecond)

	// a:1's next scrape is in flight and does not watch its context; then the
	// member moves to a:2, which may reach the same server.
	release := make(chan struct{})
	fc.update(func(fc *fakeCluster) { fc.stall["a:1"] = release })
	require.Eventually(t, func() bool { return fc.stalledOn("a:1") == 1 }, time.Second, 5*time.Millisecond)
	fc.set(nil, Member{ID: "a", Endpoint: "a:2"})
	refreshed := runRefresh(cc)

	// a:2 takes over while a:1's scrape is still in flight, which holds up a:1's stop.
	require.Eventually(t, func() bool { return reportedEndpoints(sink)["a:2"] }, 5*time.Second, 5*time.Millisecond)
	select {
	case <-refreshed:
		t.Fatal("a:1 stopped before its scrape in flight returned")
	default:
	}
	close(release)
	requireWithin(t, refreshed, "the refresh is blocked by a:1's stop")

	assert.False(t, reported(sink, "late")["true"], "a:1's scrape that returned after the hand-off was published")
	assert.Equal(t, 0, fc.runningOn("a:1"))
	assert.Equal(t, 1, fc.releasedOn("a:1"))
}

func TestClusterControllerCancelsTheScrapesOfAStoppedMember(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	fc.hang["b:1"] = true
	// Scrapes may take an hour and the test runs the refreshes, so neither the
	// scrape timeout nor the stop timeout ends a hung scrape.
	cc, logs := newObservedTestCluster(t, fc, new(consumertest.MetricsSink), time.Hour, time.Hour)
	startCluster(t.Context(), t, cc)
	require.Eventually(t, func() bool { return fc.hungOn("b:1") == 1 }, time.Second, 5*time.Millisecond)

	// b leaves the cluster during its scrape.
	fc.set(nil, Member{ID: "a", Endpoint: "a:1"})
	requireWithin(t, runRefresh(cc), "removing a member waits for its scrape in flight")
	assert.Equal(t, 1, fc.canceledOn("b:1"), "b's scrape in flight is canceled")
	assert.Equal(t, 0, fc.runningOn("b:1"))
	assert.Equal(t, 1, fc.releasedOn("b:1"))

	// Shutdown during a's scrape.
	fc.update(func(fc *fakeCluster) { fc.hang["a:1"] = true })
	require.Eventually(t, func() bool { return fc.hungOn("a:1") == 1 }, time.Second, 5*time.Millisecond)
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- cc.Shutdown(t.Context()) }()
	select {
	case err := <-shutdownErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown waits for a scrape in flight")
	}
	assert.Equal(t, 1, fc.canceledOn("a:1"))
	assert.Equal(t, 0, fc.runningOn("a:1"))
	assert.Zero(t, logs.FilterMessage("Error scraping metrics").Len(),
		"a scrape canceled because its member stopped is logged as a scrape error")
}

func TestClusterControllerKeepsUnlistedMembersWhenTheListIsIncomplete(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	cc := newTestCluster(t, fc, new(consumertest.MetricsSink))
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	// During an election, the seed only sees a and the new member c.
	fc.set(fmt.Errorf("election in progress: %w", ErrIncompleteDiscovery), Member{ID: "a", Endpoint: "a:1"}, Member{ID: "c", Endpoint: "c:1"})
	assert.Eventually(t, func() bool { return fc.runningOn("c:1") == 1 }, time.Second, 5*time.Millisecond)
	time.Sleep(100 * time.Millisecond) // several refreshes
	assert.Equal(t, 1, fc.runningOn("b:1"), "a member missing from an incomplete list is kept")

	// The complete list no longer has b.
	fc.set(nil, Member{ID: "a", Endpoint: "a:1"}, Member{ID: "c", Endpoint: "c:1"})
	assert.Eventually(t, func() bool { return fc.runningOn("b:1") == 0 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, fc.startedOn("a:1"))
}

func TestClusterControllerRequiresAReadyCheck(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	cfg := scraperhelper.NewDefaultControllerConfig()
	r, err := NewMetricsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), new(consumertest.MetricsSink),
		Settings[scraper.Metrics]{
			DiscoverMembers: fc.discover, RefreshInterval: time.Hour,
			MemberScrapers: func(ctx context.Context, m Member) (MemberScrapers[scraper.Metrics], error) {
				ms, err := fc.memberScrapers(ctx, m)
				ms.Ready = nil
				return ms, err
			},
		})
	require.NoError(t, err)
	startCluster(t.Context(), t, r.(*controller))
	assert.Equal(t, 0, fc.attemptsOn("a:1"), "a member without a Ready check is not started")
	assert.Equal(t, 1, fc.releasedOn("a:1"))
	require.NoError(t, r.Shutdown(t.Context()))
}

func TestClusterControllerKeepsMembersWhenDiscoveryFails(t *testing.T) {
	for name, fail := range map[string]func(*fakeCluster){
		"error": func(fc *fakeCluster) { fc.set(errors.New("seed unreachable")) },
		"incomplete and empty": func(fc *fakeCluster) {
			fc.set(fmt.Errorf("election in progress: %w", ErrIncompleteDiscovery))
		},
		"no usable member": func(fc *fakeCluster) {
			fc.set(nil, Member{Endpoint: "a:1"}, Member{Endpoint: "c:1"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
			sink := new(consumertest.MetricsSink)
			cc := newTestCluster(t, fc, sink)
			startCluster(t.Context(), t, cc)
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
	startCluster(t.Context(), t, cc)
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
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	assert.Equal(t, 1, fc.runningOn("a:1"))
	assert.Equal(t, 0, fc.runningOn("a:2"))
	assert.Equal(t, 0, fc.runningOn("x:1"))
}

func TestSettingsValidation(t *testing.T) {
	cfg := scraperhelper.NewDefaultControllerConfig()
	_, err := NewMetricsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), new(consumertest.MetricsSink), Settings[scraper.Metrics]{})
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
	memberScrapers := func(_ context.Context, m Member) (MemberScrapers[scraper.Logs], error) {
		ls, err := scraper.NewLogs(func(context.Context) (plog.Logs, error) {
			ld := plog.NewLogs()
			rl := ld.ResourceLogs().AppendEmpty()
			rl.Resource().Attributes().PutStr("member", m.ID)
			rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body().SetStr("sample")
			return ld, nil
		})
		return MemberScrapers[scraper.Logs]{
			Type: component.MustNewType("member"), Scrapers: []scraper.Logs{ls},
			Ready: func(context.Context) error { return nil },
		}, err
	}
	r, err := NewLogsController(&cfg, receivertest.NewNopSettings(component.MustNewType("cluster")), sink,
		Settings[scraper.Logs]{DiscoverMembers: discover, MemberScrapers: memberScrapers, RefreshInterval: time.Minute})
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

func TestClusterControllerStartDoesNotWaitForMembers(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e", "f"}
	var members []Member
	for _, id := range ids {
		members = append(members, Member{ID: id, Endpoint: id + ":1"})
	}
	fc := newFakeCluster(members...)
	// b does not answer. With no timeout set, its start may wait for the whole
	// refresh interval.
	fc.block["b:1"] = true
	sink := new(consumertest.MetricsSink)
	cc := newTestClusterWith(t, fc, sink, 0, time.Hour)

	startErr := make(chan error, 1)
	go func() { startErr <- cc.Start(t.Context(), componenttest.NewNopHost()) }()
	select {
	case err := <-startErr:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("Start waits for the members to start")
	}

	// The other members start and report while b's start is still waiting.
	require.Eventually(t, func() bool {
		seen := reportedMembers(sink)
		for _, id := range ids {
			if id != "b" && !seen[id] {
				return false
			}
		}
		return true
	}, 5*time.Second, 5*time.Millisecond, "a member that does not answer holds up the others")
	assert.Equal(t, 1, fc.attemptsOn("b:1"))
	assert.Equal(t, 0, fc.startedOn("b:1"))
	assert.Zero(t, cc.refreshes.Load(), "the first refresh is still waiting for b")

	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- cc.Shutdown(t.Context()) }()
	select {
	case err := <-shutdownErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown is blocked by b's start")
	}
	assert.Equal(t, 1, fc.releasedOn("b:1"))
	for _, id := range ids {
		assert.Equal(t, 0, fc.runningOn(id+":1"))
	}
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
		Settings[scraper.Metrics]{DiscoverMembers: fc.discover, MemberScrapers: fc.memberScrapers, RefreshInterval: time.Hour})
	require.NoError(t, err)
	cc := r.(*controller)
	startCluster(t.Context(), t, cc)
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
		Settings[scraper.Metrics]{DiscoverMembers: fc.discover, MemberScrapers: fc.memberScrapers, RefreshInterval: time.Hour})
	require.NoError(t, err)
	cc := r.(*controller)
	startCluster(t.Context(), t, cc)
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
	startCluster(startCtx, t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()
	cancel() // the start context may end once Start returns
	assert.Equal(t, "from start", fc.valueOn("a:1"))

	// b joins after Start returned and its context ended.
	fc.set(nil, Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	assert.Eventually(t, func() bool { return fc.runningOn("b:1") == 1 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, "from start", fc.valueOn("b:1"))
}

func TestClusterControllerStopsEveryMemberWhenTheClusterIsEmpty(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	cc := newTestCluster(t, fc, new(consumertest.MetricsSink))
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	// The seed's last availability group was removed: discovery succeeds and
	// lists no member.
	fc.set(nil)
	assert.Eventually(t, func() bool { return fc.runningOn("a:1") == 0 && fc.runningOn("b:1") == 0 }, time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, fc.releasedOn("a:1"))
	assert.Equal(t, 1, fc.releasedOn("b:1"))
}

// blockingSink is a sink whose consumption blocks, for the endpoints set in
// block, until its context ends.
type blockingSink struct {
	*consumertest.MetricsSink
	mu       sync.Mutex
	block    map[string]bool
	blocked  map[string]int // endpoint -> consumptions that blocked
	canceled map[string]int // endpoint -> blocked consumptions whose context ended
}

func newBlockingSink() *blockingSink {
	return &blockingSink{MetricsSink: new(consumertest.MetricsSink), block: map[string]bool{}, blocked: map[string]int{}, canceled: map[string]int{}}
}

func (s *blockingSink) ConsumeMetrics(ctx context.Context, md pmetric.Metrics) error {
	var endpoint string
	if md.ResourceMetrics().Len() > 0 {
		v, _ := md.ResourceMetrics().At(0).Resource().Attributes().Get("endpoint")
		endpoint = v.Str()
	}
	s.mu.Lock()
	block := s.block[endpoint]
	if block {
		s.blocked[endpoint]++
	}
	s.mu.Unlock()
	if !block {
		return s.MetricsSink.ConsumeMetrics(ctx, md)
	}
	<-ctx.Done() // backpressure that gives up when its context ends
	s.mu.Lock()
	s.canceled[endpoint]++
	s.mu.Unlock()
	return ctx.Err()
}

func (s *blockingSink) count(m map[string]int, endpoint string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return m[endpoint]
}

func (s *blockingSink) setBlock(endpoint string, block bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.block[endpoint] = block
}

func TestClusterControllerHandsOffDespiteBackpressure(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	sink := newBlockingSink()
	// Scrapes, and the publishing of their data, may take an hour, and the
	// test runs the refreshes.
	cc := newTestClusterWith(t, fc, sink, time.Hour, time.Hour)
	startCluster(t.Context(), t, cc)
	require.Eventually(t, func() bool { return reportedEndpoints(sink.MetricsSink)["a:1"] }, time.Second, 5*time.Millisecond)

	// The pipeline stops accepting a:1's data, then the member moves.
	sink.setBlock("a:1", true)
	require.Eventually(t, func() bool { return sink.count(sink.blocked, "a:1") == 1 }, time.Second, 5*time.Millisecond)
	fc.set(nil, Member{ID: "a", Endpoint: "a:2"})
	requireWithin(t, runRefresh(cc), "the hand-off waits for the old member's blocked publishing")
	assert.Equal(t, 1, sink.count(sink.canceled, "a:1"), "the old member's publishing is canceled")
	assert.Equal(t, 0, fc.runningOn("a:1"))
	assert.Eventually(t, func() bool { return reportedEndpoints(sink.MetricsSink)["a:2"] }, time.Second, 5*time.Millisecond)

	// Shutdown while a:2's data is blocked.
	sink.setBlock("a:2", true)
	require.Eventually(t, func() bool { return sink.count(sink.blocked, "a:2") == 1 }, time.Second, 5*time.Millisecond)
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- cc.Shutdown(t.Context()) }()
	select {
	case err := <-shutdownErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown waits for a member's blocked publishing")
	}
	assert.Equal(t, 1, sink.count(sink.canceled, "a:2"))
}

func TestClusterControllerDoesNotScrapeBeforeReady(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	sink := new(consumertest.MetricsSink)
	cc := newTestClusterWith(t, fc, sink, 0, time.Hour) // initial delay 0: the first scrape is due at start
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()
	require.Eventually(t, func() bool { return reportedEndpoints(sink)["a:1"] }, time.Second, 5*time.Millisecond)

	// The member moves, and the replacement's Ready check takes a while.
	release := make(chan struct{})
	fc.update(func(fc *fakeCluster) { fc.holdReady["a:2"] = release })
	fc.set(nil, Member{ID: "a", Endpoint: "a:2"})
	refreshed := runRefresh(cc)
	require.Eventually(t, func() bool { return fc.heldOn("a:2") == 1 }, time.Second, 5*time.Millisecond)
	time.Sleep(100 * time.Millisecond) // ten collection intervals
	assert.Equal(t, 1, fc.startedOn("a:2"), "the replacement's scrapers have started")
	assert.Zero(t, fc.scrapesOn("a:2"), "the replacement scraped before its Ready check passed")

	close(release)
	requireWithin(t, refreshed, "the refresh did not finish")
	assert.Eventually(t, func() bool { return reportedEndpoints(sink)["a:2"] }, time.Second, 5*time.Millisecond)
	assert.Positive(t, fc.scrapesOn("a:2"))
}

// failingMeterProvider cannot create counters. scraperhelper then fails to
// create a member's controller, because the controller's own receiver
// telemetry needs them.
type failingMeterProvider struct{ noop.MeterProvider }

func (failingMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter { return failingMeter{} }

type failingMeter struct{ noop.Meter }

func (failingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("meter unavailable")
}

func TestClusterControllerSurvivesAMemberControllerThatCannotBeCreated(t *testing.T) {
	cfg := scraperhelper.NewDefaultControllerConfig()
	set := receivertest.NewNopSettings(component.MustNewType("cluster"))
	set.MeterProvider = failingMeterProvider{}
	var released atomic.Int64
	r, err := NewMetricsController(&cfg, set, new(consumertest.MetricsSink), Settings[scraper.Metrics]{
		RefreshInterval: time.Hour,
		DiscoverMembers: func(context.Context) ([]Member, error) {
			return []Member{{ID: "a", Endpoint: "a:1"}}, nil
		},
		MemberScrapers: func(context.Context, Member) (MemberScrapers[scraper.Metrics], error) {
			return MemberScrapers[scraper.Metrics]{
				Type:  component.MustNewType("member"),
				Ready: func(context.Context) error { return nil },
				Shutdown: func(context.Context) error {
					released.Add(1)
					return nil
				},
			}, nil
		},
	})
	require.NoError(t, err)
	cc := r.(*controller)

	// The member's controller cannot be created. Its start fails like any
	// other, rather than panicking in the refresh.
	startCluster(t.Context(), t, cc)
	cc.mu.Lock()
	running := len(cc.members)
	cc.mu.Unlock()
	assert.Zero(t, running, "a member whose controller cannot be created is not started")
	assert.Equal(t, int64(1), released.Load(), "the member's resources are released")
	require.NoError(t, cc.Shutdown(t.Context()))
}

func TestClusterControllerStopsLeavingMembersAlongsideStarts(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	// Stopping a member may take up to the timeout, 3s. The test runs the
	// refreshes.
	cc := newTestClusterWith(t, fc, new(consumertest.MetricsSink), 3*time.Second, time.Hour)
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	// In one refresh, b leaves and is slow to stop, and c joins.
	fc.update(func(fc *fakeCluster) { fc.blockStop["b:1"] = true })
	fc.set(nil, Member{ID: "a", Endpoint: "a:1"}, Member{ID: "c", Endpoint: "c:1"})
	refreshed := runRefresh(cc)
	require.Eventually(t, func() bool { return fc.stopsOn("b:1") == 1 }, time.Second, time.Millisecond)
	assert.Eventually(t, func() bool { return fc.runningOn("c:1") == 1 }, time.Second, 5*time.Millisecond,
		"c is not started until b has stopped")
	assert.Equal(t, 1, fc.runningOn("b:1"), "b is still stopping")

	requireWithin(t, refreshed, "the refresh did not finish")
	assert.Equal(t, 0, fc.runningOn("b:1"))
	assert.Equal(t, 1, fc.releasedOn("b:1"))
}

func TestClusterControllerShutdownHonorsItsContext(t *testing.T) {
	for name, tc := range map[string]struct {
		ctx         func(t *testing.T) context.Context
		stopTimeout time.Duration
	}{
		"deadline of the caller": {
			ctx: func(t *testing.T) context.Context {
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				t.Cleanup(cancel)
				return ctx
			},
			stopTimeout: defaultStopTimeout,
		},
		"no deadline": {
			ctx:         func(t *testing.T) context.Context { return t.Context() }, // no deadline
			stopTimeout: 100 * time.Millisecond,
		},
	} {
		t.Run(name, func(t *testing.T) {
			fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
			// b's scrapers start, but b is not ready, and stopping them takes until
			// their context ends: with no timeout set, the hour-long refresh interval.
			fc.notReady["b:1"] = true
			fc.blockStop["b:1"] = true
			cc := newTestClusterWith(t, fc, new(consumertest.MetricsSink), 0, time.Hour)
			cc.stopTimeout = tc.stopTimeout
			require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
			// The first refresh is stopping b's scrapers.
			require.Eventually(t, func() bool { return fc.stopsOn("b:1") == 1 }, 5*time.Second, time.Millisecond)

			shutdownErr := make(chan error, 1)
			go func() { shutdownErr <- cc.Shutdown(tc.ctx(t)) }()
			select {
			case err := <-shutdownErr:
				require.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("Shutdown waits past its deadline for a refresh that is stopping a member")
			}
			assert.Equal(t, 0, fc.runningOn("a:1"))
			assert.Equal(t, 0, fc.runningOn("b:1"))
			assert.Equal(t, 1, fc.releasedOn("b:1"), "b's shared resources are still released")
		})
	}
}

func TestClusterControllerShutdownIsBounded(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	cc := newTestClusterWith(t, fc, new(consumertest.MetricsSink), 0, time.Hour)
	cc.stopTimeout = 200 * time.Millisecond
	startCluster(t.Context(), t, cc)
	require.Equal(t, 1, fc.runningOn("b:1"))

	// b stops answering: closing its connections blocks until their context ends.
	fc.update(func(fc *fakeCluster) { fc.blockStop["b:1"] = true })
	began := time.Now()
	shutdownErr := make(chan error, 1)
	go func() { shutdownErr <- cc.Shutdown(t.Context()) }() // no deadline
	select {
	case err := <-shutdownErr:
		require.ErrorIs(t, err, context.DeadlineExceeded, "b's stop gives up at the bound")
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown, given no deadline, waits for a member that does not stop")
	}
	assert.Less(t, time.Since(began), 2*time.Second)
	assert.Equal(t, 0, fc.runningOn("a:1"))
	assert.Equal(t, 1, fc.releasedOn("b:1"), "b's shared resources are still released")
}

func TestClusterControllerWaitsAnIntervalAfterASlowRefresh(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	// b's start never finishes, so every refresh waits for it until the step
	// timeout: with no timeout set, the whole 50ms refresh interval.
	fc.block["b:1"] = true
	cc := newTestClusterWith(t, fc, new(consumertest.MetricsSink), 0, 50*time.Millisecond)
	require.NoError(t, cc.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	require.Eventually(t, func() bool { return len(fc.discoveryTimes()) >= 4 }, 5*time.Second, 5*time.Millisecond)
	times := fc.discoveryTimes()
	for i := 1; i < len(times); i++ {
		// 50ms waiting for b, then a whole interval.
		assert.GreaterOrEqual(t, times[i].Sub(times[i-1]), 95*time.Millisecond,
			"refresh %d began right after the one before it", i)
	}
}

func TestClusterControllerLogsAMemberThatStaysDownOnce(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"}, Member{ID: "b", Endpoint: "b:1"})
	fc.failStart["b:1"] = true
	cc, logs := newObservedTestCluster(t, fc, new(consumertest.MetricsSink), 0, 20*time.Millisecond)
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	require.Eventually(t, func() bool { return fc.attemptsOn("b:1") >= 3 }, 5*time.Second, 5*time.Millisecond)
	failed := logs.FilterMessage("Failed to start the scrapers of a cluster member; retrying at each refresh").
		FilterField(zap.String("member", "b"))
	assert.Equal(t, 1, failed.FilterLevelExact(zapcore.WarnLevel).Len(), "a member that stays down is warned about once")
	assert.GreaterOrEqual(t, failed.FilterLevelExact(zapcore.DebugLevel).Len(), 1)
	assert.Equal(t, 1, logs.FilterMessage("Started scraping a cluster member").FilterField(zap.String("member", "a")).Len(),
		"a healthy member is logged as soon as it starts")

	fc.update(func(fc *fakeCluster) { fc.failStart["b:1"] = false })
	started := func() []observer.LoggedEntry {
		return logs.FilterMessage("Started scraping a cluster member").FilterField(zap.String("member", "b")).All()
	}
	require.Eventually(t, func() bool { return len(started()) == 1 }, 5*time.Second, 5*time.Millisecond)
	assert.GreaterOrEqual(t, started()[0].ContextMap()["failed_attempts"], int64(3))
}

func TestClusterControllerLogsAFailingDiscoveryOnce(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	cc, logs := newObservedTestCluster(t, fc, new(consumertest.MetricsSink), 0, 20*time.Millisecond)
	startCluster(t.Context(), t, cc)
	defer func() { require.NoError(t, cc.Shutdown(t.Context())) }()

	fc.set(errors.New("seed unreachable"))
	before := len(fc.discoveryTimes())
	require.Eventually(t, func() bool { return len(fc.discoveryTimes()) >= before+3 }, 5*time.Second, 5*time.Millisecond)
	failed := logs.FilterMessage("Cluster member discovery failed; keeping the current members")
	assert.Equal(t, 1, failed.FilterLevelExact(zapcore.WarnLevel).Len(), "a seed that stays down is warned about once")
	assert.GreaterOrEqual(t, failed.FilterLevelExact(zapcore.DebugLevel).Len(), 1)

	fc.set(nil, Member{ID: "a", Endpoint: "a:1"})
	require.Eventually(t, func() bool { return logs.FilterMessage("Cluster member discovery succeeded again").Len() == 1 },
		5*time.Second, 5*time.Millisecond)
	assert.Equal(t, 1, fc.runningOn("a:1"))
}

func TestClusterControllerDoesNotRefreshOnceShuttingDown(t *testing.T) {
	fc := newFakeCluster(Member{ID: "a", Endpoint: "a:1"})
	cc, logs := newObservedTestCluster(t, fc, new(consumertest.MetricsSink), 0, time.Hour)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cc.refresh(ctx)
	assert.Empty(t, fc.discoveryTimes(), "discovery ran on a canceled context")
	assert.Zero(t, logs.FilterLevelExact(zapcore.WarnLevel).Len())
}

func TestMemberFields(t *testing.T) {
	assert.Equal(t, []zap.Field{zap.String("member", "mongo1:27017")},
		memberFields(Member{ID: "mongo1:27017", Endpoint: "Mongo1:27017"}), "the endpoint is the ID")
	assert.Equal(t, []zap.Field{zap.String("member", "SQL1"), zap.String("endpoint", "sql1:1433")},
		memberFields(Member{ID: "SQL1", Endpoint: "sql1:1433"}))
}
