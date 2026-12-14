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
}

func newController(cfg *scraperhelper.ControllerConfig, set receiver.Settings, s Settings, newMember newMemberFunc) (*controller, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	return &controller{
		cfg:       cfg,
		set:       set,
		s:         s,
		newMember: newMember,
		members:   map[string]*runningMember{},
		done:      make(chan struct{}),
	}, nil
}

// Start discovers the members once, starts their scrapers and then refreshes
// the member list every RefreshInterval. A failed first discovery is not
// fatal: it is retried at the next refresh.
func (c *controller) Start(ctx context.Context, host component.Host) error {
	c.host = host
	c.refresh(ctx)

	loopCtx := context.WithoutCancel(ctx)
	c.wg.Go(func() {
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

// Shutdown stops the refresh loop and every member's scrapers.
func (c *controller) Shutdown(ctx context.Context) error {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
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

func (c *controller) discover(ctx context.Context) ([]Member, error) {
	timeout := c.cfg.Timeout
	if timeout <= 0 || timeout > c.s.RefreshInterval {
		timeout = c.s.RefreshInterval
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	members, err := c.s.DiscoverMembers(dctx)
	if err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return nil, errors.New("no members returned")
	}
	return members, nil
}

// refresh compares the discovered members with the running ones: new members
// are started, members that left are stopped and members whose endpoint changed
// are restarted. If discovery fails, the running members are kept.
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

	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.done:
		return // shutting down
	default:
	}

	var added, removed []string
	for id, rm := range c.members {
		if m, ok := found[id]; ok && m.Endpoint == rm.member.Endpoint {
			continue
		}
		if err := rm.stop(ctx); err != nil {
			logger.Warn("Failed to stop the scrapers of a cluster member", zap.String("member", id), zap.Error(err))
		}
		delete(c.members, id)
		removed = append(removed, id)
	}
	for id, m := range found {
		if _, ok := c.members[id]; ok {
			continue
		}
		rm, err := c.startMember(ctx, m)
		if err != nil {
			logger.Warn("Failed to start the scrapers of a cluster member; retrying at the next refresh",
				zap.String("member", id), zap.String("endpoint", m.Endpoint), zap.Error(err))
			continue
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

func (c *controller) startMember(ctx context.Context, m Member) (*runningMember, error) {
	opts, shutdown, err := c.s.MemberScrapers(ctx, m)
	if err != nil {
		return nil, errors.Join(err, shutdown.Shutdown(ctx))
	}
	mSet := c.set
	mSet.Logger = c.set.Logger.With(zap.String("member", m.ID))
	ctl, err := c.newMember(mSet, opts)
	if err != nil {
		return nil, errors.Join(err, shutdown.Shutdown(ctx))
	}
	rm := &runningMember{member: m, ctl: ctl, shutdown: shutdown}
	if err := ctl.Start(ctx, c.host); err != nil {
		return nil, errors.Join(err, rm.stop(ctx))
	}
	return rm, nil
}
