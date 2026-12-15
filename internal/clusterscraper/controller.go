// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clusterscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/clusterscraper"

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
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
func NewMetricsController(cfg *scraperhelper.ControllerConfig, set receiver.Settings, next consumer.Metrics, s Settings) (receiver.Metrics, error) {
	memberCfg := memberControllerConfig(cfg)
	return newController(cfg, set, s, func(mSet receiver.Settings, opts []scraperhelper.ControllerOption) (component.Component, error) {
		return scraperhelper.NewMetricsController(memberCfg, mSet, next, opts...)
	})
}

// NewLogsController is the logs counterpart of NewMetricsController.
func NewLogsController(cfg *scraperhelper.ControllerConfig, set receiver.Settings, next consumer.Logs, s Settings) (receiver.Logs, error) {
	memberCfg := memberControllerConfig(cfg)
	return newController(cfg, set, s, func(mSet receiver.Settings, opts []scraperhelper.ControllerOption) (component.Component, error) {
		return scraperhelper.NewLogsController(memberCfg, mSet, next, opts...)
	})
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

type newMemberFunc func(receiver.Settings, []scraperhelper.ControllerOption) (component.Component, error)

type runningMember struct {
	member   Member
	ctl      component.Component
	shutdown component.ShutdownFunc
}

func (rm *runningMember) stop(ctx context.Context) error {
	var errs []error
	if rm.ctl != nil {
		errs = append(errs, rm.ctl.Shutdown(ctx))
	}
	return errors.Join(append(errs, rm.shutdown.Shutdown(ctx))...)
}

type controller struct {
	cfg       *scraperhelper.ControllerConfig
	set       receiver.Settings
	s         Settings
	newMember newMemberFunc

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
}

func newController(cfg *scraperhelper.ControllerConfig, set receiver.Settings, s Settings, newMember newMemberFunc) (*controller, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	lifeCtx, stopLife := context.WithCancel(context.Background())
	return &controller{
		cfg:       cfg,
		set:       set,
		s:         s,
		newMember: newMember,
		members:   map[string]*runningMember{},
		done:      make(chan struct{}),
		lifeCtx:   lifeCtx,
		stopLife:  stopLife,
	}, nil
}

// Start discovers the members once, starts their scrapers and then refreshes
// the member list every RefreshInterval. A failed first discovery is not
// fatal: it is retried at the next refresh.
//
// Every refresh runs with the values of ctx, so members discovered later are
// set up like the first ones. The first refresh ends when ctx does; the later
// ones do not depend on ctx. Shutdown cancels both.
func (c *controller) Start(ctx context.Context, host component.Host) error {
	c.host = host
	startCtx, cancel := c.untilShutdown(ctx)
	defer cancel()
	c.refresh(startCtx)

	loopCtx, cancelLoop := c.untilShutdown(context.WithoutCancel(ctx))
	c.wg.Go(func() {
		defer cancelLoop()
		ticker := time.NewTicker(c.s.RefreshInterval)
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
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.lifeCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// Shutdown stops the refresh loop, cancels a refresh in progress and stops
// every member's scrapers.
func (c *controller) Shutdown(ctx context.Context) error {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
	c.stopLife()
	c.wg.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	var errs []error
	for id, rm := range c.members {
		errs = append(errs, rm.stop(ctx))
		delete(c.members, id)
	}
	return errors.Join(errs...)
}

// stepTimeout bounds one discovery call and the startup of one member: the
// configured timeout, but no longer than the refresh interval.
func (c *controller) stepTimeout() time.Duration {
	timeout := c.cfg.Timeout
	if timeout <= 0 || timeout > c.s.RefreshInterval {
		timeout = c.s.RefreshInterval
	}
	return timeout
}

func (c *controller) discover(ctx context.Context) ([]Member, error) {
	dctx, cancel := context.WithTimeout(ctx, c.stepTimeout())
	defer cancel()
	return c.s.DiscoverMembers(dctx)
}

// refresh compares the discovered members with the running ones: new members
// are started, members that left are stopped and members whose endpoint changed
// are replaced. If discovery fails or returns no usable member, the running
// members are kept.
//
// A replacement is started before the member it replaces is stopped. If it
// fails to start, the member keeps running at its current endpoint and the
// replacement is tried again at the next refresh. When it starts, both may
// report once before the old one is stopped.
func (c *controller) refresh(ctx context.Context) {
	logger := c.set.Logger
	members, err := c.discover(ctx)
	if err != nil {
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
	if len(found) == 0 {
		logger.Warn("Cluster member discovery returned no usable members; keeping the current members",
			zap.Int("returned", len(members)))
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return // shutting down
	default:
	}

	var added, removed []string
	for id, rm := range c.members {
		if _, ok := found[id]; ok {
			continue
		}
		c.stopMember(ctx, rm)
		delete(c.members, id)
		removed = append(removed, id)
	}
	for id, m := range found {
		old, running := c.members[id]
		if running && old.member.Endpoint == m.Endpoint {
			continue
		}
		if ctx.Err() != nil {
			break // shutting down, or the start of the receiver was canceled
		}
		rm, err := c.startMember(ctx, m)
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
			continue
		}
		if running {
			c.stopMember(ctx, old)
			removed = append(removed, fmt.Sprintf("%s@%s", id, old.member.Endpoint))
		}
		c.members[id] = rm
		added = append(added, fmt.Sprintf("%s@%s", id, m.Endpoint))
	}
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

// startMember sets up and starts the scrapers of one member. Setup and start
// share a deadline of stepTimeout, so a member that does not answer cannot hold
// up the members after it or Shutdown. scraperhelper does not keep the start
// context for its scrapes, so the deadline does not apply to them.
func (c *controller) startMember(ctx context.Context, m Member) (*runningMember, error) {
	sctx, cancel := context.WithTimeout(ctx, c.stepTimeout())
	defer cancel()

	opts, shutdown, err := c.s.MemberScrapers(sctx, m)
	if err != nil {
		return nil, errors.Join(err, c.cleanup(ctx, shutdown.Shutdown))
	}
	mSet := c.set
	mSet.Logger = c.set.Logger.With(zap.String("member", m.ID))
	ctl, err := c.newMember(mSet, opts)
	if err != nil {
		return nil, errors.Join(err, c.cleanup(ctx, shutdown.Shutdown))
	}
	rm := &runningMember{member: m, ctl: ctl, shutdown: shutdown}
	if err := ctl.Start(sctx, c.host); err != nil {
		return nil, errors.Join(err, c.cleanup(ctx, rm.stop))
	}
	return rm, nil
}

// cleanup runs stop, which releases a member's scrapers, with a context that
// Shutdown does not cancel, so the member's connections are still released if
// Shutdown starts meanwhile. The context ends after stepTimeout, so a member that
// does not stop cannot hold up the refresh, and Shutdown, for longer than that.
func (c *controller) cleanup(ctx context.Context, stop func(context.Context) error) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.stepTimeout())
	defer cancel()
	return stop(cctx)
}
