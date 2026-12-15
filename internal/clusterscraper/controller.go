// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clusterscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/clusterscraper"

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.uber.org/zap"
)

// NewMetricsController returns a receiver.Metrics that discovers the members of
// a cluster and runs one scraperhelper metrics controller per member, each on
// its own schedule and connections. Every member reports under the receiver's
// ID, so the collector's own receiver telemetry adds up across members.
//
// When cfg.Timeout is 0, each member's scrapes get a deadline equal to
// cfg.CollectionInterval (see memberControllerConfig).
func NewMetricsController(cfg *scraperhelper.ControllerConfig, set receiver.Settings, next consumer.Metrics, s Settings[scraper.Metrics]) (receiver.Metrics, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	memberCfg := memberControllerConfig(cfg)
	build := func(ctx context.Context, rm *runningMember, mSet receiver.Settings) error {
		ms, err := s.MemberScrapers(ctx, rm.member)
		rm.ready, rm.shutdown = ms.Ready, ms.Shutdown
		if err != nil {
			return err
		}
		if ms.Ready == nil {
			return errors.New("MemberScrapers returned no Ready check")
		}
		opts := make([]scraperhelper.ControllerOption, 0, len(ms.Scrapers))
		for _, sc := range ms.Scrapers {
			wrapped, wrapErr := scraper.NewMetrics(func(ctx context.Context) (pmetric.Metrics, error) {
				return memberScrape(ctx, rm, pmetric.NewMetrics, sc.ScrapeMetrics)
			}, scraper.WithStart(sc.Start), scraper.WithShutdown(sc.Shutdown))
			if wrapErr != nil {
				return wrapErr
			}
			opts = append(opts, scraperhelper.AddMetricsScraper(ms.Type, wrapped))
		}
		publish, err := consumer.NewMetrics(func(ctx context.Context, md pmetric.Metrics) error {
			return rm.publish(ctx, func(ctx context.Context) error { return next.ConsumeMetrics(ctx, md) })
		})
		if err != nil {
			return err
		}
		// Set rm.ctl only on success: on some errors scraperhelper returns a
		// typed-nil controller, which rm.stop would then shut down.
		ctl, err := scraperhelper.NewMetricsController(memberCfg, mSet, publish, opts...)
		if err != nil {
			return err
		}
		rm.ctl = ctl
		return nil
	}
	return newController(cfg, set, s.DiscoverMembers, s.RefreshInterval, build), nil
}

// NewLogsController is the logs counterpart of NewMetricsController.
func NewLogsController(cfg *scraperhelper.ControllerConfig, set receiver.Settings, next consumer.Logs, s Settings[scraper.Logs]) (receiver.Logs, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	memberCfg := memberControllerConfig(cfg)
	build := func(ctx context.Context, rm *runningMember, mSet receiver.Settings) error {
		ms, err := s.MemberScrapers(ctx, rm.member)
		rm.ready, rm.shutdown = ms.Ready, ms.Shutdown
		if err != nil {
			return err
		}
		if ms.Ready == nil {
			return errors.New("MemberScrapers returned no Ready check")
		}
		opts := make([]scraperhelper.ControllerOption, 0, len(ms.Scrapers))
		for _, sc := range ms.Scrapers {
			wrapped, wrapErr := scraper.NewLogs(func(ctx context.Context) (plog.Logs, error) {
				return memberScrape(ctx, rm, plog.NewLogs, sc.ScrapeLogs)
			}, scraper.WithStart(sc.Start), scraper.WithShutdown(sc.Shutdown))
			if wrapErr != nil {
				return wrapErr
			}
			opts = append(opts, scraperhelper.AddFactoryWithConfig(scraper.NewFactory(ms.Type, nil,
				scraper.WithLogs(func(context.Context, scraper.Settings, component.Config) (scraper.Logs, error) {
					return wrapped, nil
				}, component.StabilityLevelAlpha)), nil))
		}
		publish, err := consumer.NewLogs(func(ctx context.Context, ld plog.Logs) error {
			return rm.publish(ctx, func(ctx context.Context) error { return next.ConsumeLogs(ctx, ld) })
		})
		if err != nil {
			return err
		}
		ctl, err := scraperhelper.NewLogsController(memberCfg, mSet, publish, opts...)
		if err != nil {
			return err
		}
		rm.ctl = ctl
		return nil
	}
	return newController(cfg, set, s.DiscoverMembers, s.RefreshInterval, build), nil
}

// memberControllerConfig returns the controller config each member runs with.
// A scrape without a deadline can block forever on a member that accepted the
// connection but stopped answering, and the member's next scrape does not start
// until the blocked one returns. So when no timeout is set, a member's scrape is
// bounded by the collection interval. An explicit timeout is kept as is.
func memberControllerConfig(cfg *scraperhelper.ControllerConfig) *scraperhelper.ControllerConfig {
	memberCfg := *cfg
	if memberCfg.Timeout == 0 {
		memberCfg.Timeout = memberCfg.CollectionInterval
	}
	return &memberCfg
}

// buildMemberFunc sets up the scrapers of rm.member: it sets rm.ctl, rm.ready
// and rm.shutdown. rm.shutdown is set even when it fails.
type buildMemberFunc func(ctx context.Context, rm *runningMember, mSet receiver.Settings) error

type runningMember struct {
	member   Member
	ctl      component.Component
	ready    func(context.Context) error
	shutdown component.ShutdownFunc
	pub      *publication
	// turn is closed when the member takes over the publication.
	turn chan struct{}

	// life ends when the member is stopped or the controller shuts down, and so
	// do the member's scrapes and publishing in progress (see withLife).
	life   context.Context
	retire context.CancelFunc
}

// withLife returns a copy of ctx that also ends when the member is stopped.
// scraperhelper does not cancel a scrape in progress when it shuts down; it
// waits for it, and for the publishing of its data, to return.
func (rm *runningMember) withLife(ctx context.Context) (context.Context, context.CancelFunc) {
	return cancelWith(ctx, rm.life)
}

// awaitTurn waits until the member has taken over the publication and reports
// whether it still owns it, so a scraper does not scrape before its Ready
// check has passed, or after the member was replaced.
func (rm *runningMember) awaitTurn(ctx context.Context) bool {
	select {
	case <-rm.turn:
	case <-ctx.Done():
		return false
	}
	return ctx.Err() == nil && rm.pub.owns(rm)
}

// memberScrape runs one of rm's scrapes. It waits for rm's turn, so a scraper
// that keeps state between scrapes, such as a cursor, does not advance it for
// data that would be dropped. When it is not rm's turn, nothing is scraped.
func memberScrape[T any](ctx context.Context, rm *runningMember, empty func() T, scrape func(context.Context) (T, error)) (T, error) {
	ctx, cancel := rm.withLife(ctx)
	defer cancel()
	if !rm.awaitTurn(ctx) {
		return empty(), nil
	}
	return scrape(ctx)
}

// publish hands data the member scraped to consume, if the member owns the
// publication. The context passed to consume also ends when the member is
// stopped, so a consumer that blocks on backpressure lets go at hand-off.
func (rm *runningMember) publish(ctx context.Context, consume func(context.Context) error) error {
	ctx, cancel := rm.withLife(ctx)
	defer cancel()
	return rm.pub.publish(rm, func() error { return consume(ctx) })
}

// stop cancels the member's scrapes and publishing in progress, stops its
// scrapers and releases what they share.
func (rm *runningMember) stop(ctx context.Context) error {
	rm.retire()
	var errs []error
	if rm.ctl != nil {
		errs = append(errs, rm.ctl.Shutdown(ctx))
	}
	return errors.Join(append(errs, rm.shutdown.Shutdown(ctx))...)
}

// publication lets one of a member's controllers scrape and publish at a time,
// so the member's series keep a single writer. A controller scrapes and
// publishes only once it owns the publication. When a member moves, the old
// controller is stopped from scraping and publishing, and ownership passes to
// the replacement after its Ready check. Data the old controller returns after
// that is dropped. A consumer that ignores its context holds up the hand-off
// until it returns.
type publication struct {
	mu    sync.RWMutex
	owner *runningMember
}

func (p *publication) owns(rm *runningMember) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.owner == rm
}

func (p *publication) publish(rm *runningMember, consume func() error) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.owner != rm {
		return nil // not ready yet, or replaced
	}
	return consume()
}

// handOff makes rm the owner. It waits for the current owner's publishing in
// progress, so the current owner must be retired first.
func (p *publication) handOff(rm *runningMember) {
	p.mu.Lock()
	p.owner = rm
	p.mu.Unlock()
	close(rm.turn)
}

type controller struct {
	cfg             *scraperhelper.ControllerConfig
	set             receiver.Settings
	discoverMembers DiscoverMembersFunc
	refreshInterval time.Duration
	build           buildMemberFunc

	host    component.Host
	mu      sync.Mutex
	members map[string]*runningMember
	done    chan struct{}
	wg      sync.WaitGroup

	// lifeCtx is canceled by Shutdown. The refresh contexts derive their
	// cancellation from it (see untilShutdown), so a refresh that is discovering
	// or starting members stops waiting and Shutdown is not held up by it.
	lifeCtx  context.Context
	stopLife context.CancelFunc

	// shutdownCtx ends when the context passed to Shutdown does. It bounds the
	// member stops of a refresh still in progress (see cleanup), so Shutdown
	// does not wait for them past its own deadline.
	shutdownCtx       context.Context
	shutdownCtxExpire context.CancelFunc

	// refreshes counts the refreshes that have run to the end.
	refreshes atomic.Int64
}

func newController(cfg *scraperhelper.ControllerConfig, set receiver.Settings, discover DiscoverMembersFunc, refreshInterval time.Duration, build buildMemberFunc) *controller {
	lifeCtx, stopLife := context.WithCancel(context.Background())
	shutdownCtx, shutdownCtxExpire := context.WithCancel(context.Background())
	return &controller{
		cfg:               cfg,
		set:               set,
		discoverMembers:   discover,
		refreshInterval:   refreshInterval,
		build:             build,
		members:           map[string]*runningMember{},
		done:              make(chan struct{}),
		lifeCtx:           lifeCtx,
		stopLife:          stopLife,
		shutdownCtx:       shutdownCtx,
		shutdownCtxExpire: shutdownCtxExpire,
	}
}

// Start returns at once. In the background, it discovers the members, starts
// their scrapers and then refreshes the member list every RefreshInterval, so
// a member that does not answer cannot hold up the collector's startup. A
// failed first discovery is retried at the next refresh.
//
// Every refresh runs with the values of ctx, so members discovered later are
// set up like the first ones, but no refresh depends on ctx ending. Shutdown
// cancels a refresh in progress.
func (c *controller) Start(ctx context.Context, host component.Host) error {
	c.host = host
	loopCtx, cancelLoop := c.untilShutdown(context.WithoutCancel(ctx))
	c.wg.Go(func() {
		defer cancelLoop()
		c.refresh(loopCtx)
		ticker := time.NewTicker(c.refreshInterval)
		defer ticker.Stop()
		for {
			select {
			case <-c.done:
				return
			case <-ticker.C:
				c.refresh(loopCtx)
			}
		}
	})
	return nil
}

// untilShutdown returns a copy of ctx that Shutdown also cancels.
func (c *controller) untilShutdown(ctx context.Context) (context.Context, context.CancelFunc) {
	return cancelWith(ctx, c.lifeCtx)
}

// cancelWith returns a copy of ctx that is also canceled when other ends.
func cancelWith(ctx, other context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(other, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// Shutdown stops the refresh loop, cancels a refresh in progress and stops
// every member's scrapers together, canceling their scrapes in progress. A
// refresh that is stopping members gives them until ctx ends, or the timeout,
// whichever comes first. A receiver function or scrape that ignores its
// context holds up Shutdown until it returns.
func (c *controller) Shutdown(ctx context.Context) error {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	c.stopLife()
	stopExpire := context.AfterFunc(ctx, c.shutdownCtxExpire)
	defer stopExpire()
	c.wg.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	errs := make([]error, 0, len(c.members))
	var errsMu sync.Mutex
	var wg sync.WaitGroup
	for id, rm := range c.members {
		delete(c.members, id)
		wg.Go(func() {
			err := rm.stop(ctx)
			errsMu.Lock()
			errs = append(errs, err)
			errsMu.Unlock()
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// stepTimeout bounds one discovery call and the startup of one member: the
// configured timeout, but no longer than the refresh interval.
func (c *controller) stepTimeout() time.Duration {
	timeout := c.cfg.Timeout
	if timeout <= 0 || timeout > c.refreshInterval {
		timeout = c.refreshInterval
	}
	return timeout
}

func (c *controller) discover(ctx context.Context) ([]Member, error) {
	dctx, cancel := context.WithTimeout(ctx, c.stepTimeout())
	defer cancel()
	return c.discoverMembers(dctx)
}

// refresh compares the discovered members with the running ones: new members
// are started, members that left are stopped and members whose endpoint changed
// are replaced; an empty list stops every member. If discovery fails, or
// returns members none of which is usable, the running members are kept. If the list is incomplete (ErrIncompleteDiscovery), the
// members it lists are started or replaced and no member is stopped.
//
// A replacement is started and checked with Ready before the member it
// replaces is stopped, and it publishes only from then on (see publication).
// If it fails to start or is not ready, the member keeps running at its
// current endpoint and the replacement is tried again at the next refresh.
func (c *controller) refresh(ctx context.Context) {
	defer c.refreshes.Add(1)
	logger := c.set.Logger
	members, err := c.discover(ctx)
	incomplete := errors.Is(err, ErrIncompleteDiscovery)
	if err != nil && !incomplete {
		logger.Warn("Cluster member discovery failed; keeping the current members", zap.Error(err))
		return
	}
	found := make(map[string]Member, len(members))
	for _, m := range members {
		if m.ID == "" {
			logger.Warn("Ignoring a cluster member without an ID", zap.String("endpoint", m.Endpoint))
			continue
		}
		if _, dup := found[m.ID]; dup {
			logger.Warn("Ignoring a duplicate cluster member", zap.String("member", m.ID), zap.String("endpoint", m.Endpoint))
			continue
		}
		found[m.ID] = m
	}
	// A complete, empty list means the cluster has no members left, and they
	// are all stopped. A list whose members are all unusable is malformed, and
	// an incomplete one says nothing about the members it leaves out.
	if len(found) == 0 && (len(members) > 0 || incomplete) {
		logger.Warn("Cluster member discovery returned no usable members; keeping the current members",
			zap.Int("returned", len(members)), zap.Error(err))
		return
	}
	if incomplete {
		logger.Debug("Cluster member list is incomplete; keeping the members it does not list", zap.Error(err))
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return // shutting down
	default:
	}

	// Members that left are stopped, and the new members and the
	// replacements started, all at once, so a member that does not answer,
	// whether stopping or starting, does not hold up the others. Each new
	// member takes over as soon as it is ready. The goroutines share c.members
	// under resultsMu, since this refresh holds c.mu until they are done.
	var added, removed []string
	var wg sync.WaitGroup
	for id, rm := range c.members {
		if _, ok := found[id]; ok || incomplete {
			continue
		}
		delete(c.members, id)
		removed = append(removed, id)
		wg.Go(func() { c.stopMember(ctx, rm) })
	}

	type memberStart struct {
		member Member
		old    *runningMember // the member being replaced, if any
	}
	var starts []memberStart
	for id, m := range found {
		if old, running := c.members[id]; !running || old.member.Endpoint != m.Endpoint {
			starts = append(starts, memberStart{member: m, old: old})
		}
	}
	if ctx.Err() != nil {
		starts = nil // shutting down
	}
	var resultsMu sync.Mutex
	for _, st := range starts {
		id, m, old, running := st.member.ID, st.member, st.old, st.old != nil
		pub := &publication{}
		if running {
			pub = old.pub
		}
		wg.Go(func() {
			rm, err := c.startMember(ctx, m, pub)
			if err != nil {
				if running {
					logger.Warn("Failed to start the scrapers of a cluster member at its new endpoint; "+
						"keeping its current endpoint and retrying at the next refresh",
						zap.String("member", id), zap.String("endpoint", m.Endpoint),
						zap.String("current_endpoint", old.member.Endpoint), zap.Error(err))
				} else {
					logger.Warn("Failed to start the scrapers of a cluster member; retrying at the next refresh",
						zap.String("member", id), zap.String("endpoint", m.Endpoint), zap.Error(err))
				}
				return
			}
			if running {
				// Stop the old scrapers' scraping and publishing first, so the
				// hand-off does not wait on a consumer that is applying backpressure.
				old.retire()
			}
			pub.handOff(rm)
			if running {
				c.stopMember(ctx, old)
			}
			resultsMu.Lock()
			defer resultsMu.Unlock()
			c.members[id] = rm
			added = append(added, fmt.Sprintf("%s@%s", id, m.Endpoint))
			if running {
				removed = append(removed, fmt.Sprintf("%s@%s", id, old.member.Endpoint))
			}
		})
	}
	wg.Wait()
	if len(added) > 0 || len(removed) > 0 {
		sort.Strings(added)
		sort.Strings(removed)
		logger.Info("Cluster members changed",
			zap.Int("members", len(c.members)), zap.Strings("added", added), zap.Strings("removed", removed))
	}
}

// stopMember stops the scrapers of a member that left or was replaced.
func (c *controller) stopMember(ctx context.Context, rm *runningMember) {
	if err := c.cleanup(ctx, rm.stop); err != nil {
		c.set.Logger.Warn("Failed to stop the scrapers of a cluster member",
			zap.String("member", rm.member.ID), zap.String("endpoint", rm.member.Endpoint), zap.Error(err))
	}
}

// startMember sets up and starts the scrapers of one member and checks that it
// is ready. Setup, start and the check share a deadline of stepTimeout, so a
// member that does not answer cannot hold up the next refresh or Shutdown.
// scraperhelper does not keep the start context for its scrapes, so the
// deadline does not apply to them. The member does not publish until pub is
// handed off to it.
func (c *controller) startMember(ctx context.Context, m Member, pub *publication) (*runningMember, error) {
	sctx, cancel := context.WithTimeout(ctx, c.stepTimeout())
	defer cancel()

	life, retire := context.WithCancel(c.lifeCtx)
	rm := &runningMember{member: m, pub: pub, turn: make(chan struct{}), life: life, retire: retire}
	mSet := c.set
	mSet.Logger = c.set.Logger.With(zap.String("member", m.ID))
	if err := c.build(sctx, rm, mSet); err != nil {
		return nil, errors.Join(err, c.cleanup(ctx, rm.stop))
	}
	if err := rm.ctl.Start(sctx, c.host); err != nil {
		return nil, errors.Join(err, c.cleanup(ctx, rm.stop))
	}
	if err := rm.ready(sctx); err != nil {
		return nil, errors.Join(fmt.Errorf("member is not ready: %w", err), c.cleanup(ctx, rm.stop))
	}
	return rm, nil
}

// cleanup runs stop, which releases a member's scrapers, with a context that
// Shutdown does not cancel as soon as it starts, so the member's connections
// are still released if Shutdown starts meanwhile. The context ends after
// stepTimeout, or when the context passed to Shutdown ends. Stopping also
// cancels the member's scrapes in progress, but scraperhelper waits for a
// scrape to return before it stops the scrapers, so a scrape that ignores its
// context holds up the refresh, and Shutdown, until it returns.
func (c *controller) cleanup(ctx context.Context, stop func(context.Context) error) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.stepTimeout())
	defer cancel()
	cctx, cancelExpire := cancelWith(cctx, c.shutdownCtx)
	defer cancelExpire()
	return stop(cctx)
}
