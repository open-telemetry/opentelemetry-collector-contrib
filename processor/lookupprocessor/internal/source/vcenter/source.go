// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package vcenter provides a lookup source that maps virtual machine
// identities to their vSphere placement (ESXi host, cluster, datacenter, ...).
package vcenter // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/source/vcenter"

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vmware/govmomi/fault"
	"github.com/vmware/govmomi/property"
	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

const (
	sourceType = "vcenter"

	// The wait before retrying a failed connection or load starts at initialRetryDelay
	// and doubles up to maxRetryDelay.
	initialRetryDelay = 5 * time.Second
	maxRetryDelay     = 5 * time.Minute

	// logoutTimeout bounds the logout call made on shutdown.
	logoutTimeout = 5 * time.Second
)

// NewFactory creates the factory of the vcenter lookup source.
func NewFactory() lookupsource.SourceFactory {
	return lookupsource.NewSourceFactory(sourceType, createDefaultConfig, createSource)
}

func createDefaultConfig() lookupsource.SourceConfig {
	return &Config{
		MinRefreshInterval: time.Minute,
		Timeout:            30 * time.Second,
	}
}

func createSource(_ context.Context, settings lookupsource.CreateSettings, cfg lookupsource.SourceConfig) (lookupsource.Source, error) {
	return &vcenterSource{
		cfg:               cfg.(*Config),
		logger:            settings.TelemetrySettings.Logger,
		initialRetryDelay: initialRetryDelay,
		maxRetryDelay:     maxRetryDelay,
	}, nil
}

// vcenterSource keeps an in-memory copy of the vCenter inventory. Lookups only
// read that copy and never call vCenter.
type vcenterSource struct {
	cfg    *Config
	logger *zap.Logger

	// initialRetryDelay and maxRetryDelay bound the wait between retries. They are fields so tests can shorten them.
	initialRetryDelay time.Duration
	maxRetryDelay     time.Duration

	snap atomic.Pointer[snapshot]

	// client and sessions are only used by the goroutine started in Start. Shutdown
	// reads them after that goroutine has stopped.
	client   *vim25.Client
	sessions *session.Manager
	// loaded is true once the first inventory load succeeded. Only that goroutine uses it.
	loaded bool

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (*vcenterSource) Type() string { return sourceType }

// Lookup returns the placement of the virtual machine identified by key. The
// returned map is shared and must not be modified.
func (s *vcenterSource) Lookup(_ context.Context, key string) (any, bool, error) {
	snap := s.snap.Load()
	if snap == nil {
		return nil, false, nil
	}
	e, ok := snap.byKey[normalizeKey(key)]
	if !ok {
		return nil, false, nil
	}
	return e.fields, true, nil
}

// Start returns right away. A background goroutine connects to vCenter, loads the
// inventory and keeps it up to date. Until the first load succeeds, lookups find
// nothing and telemetry passes through unchanged, so an unreachable vCenter does
// not stop the collector from starting.
func (s *vcenterSource) Start(ctx context.Context, _ component.Host) error {
	// The goroutine outlives Start, so it must not stop when Start's context ends.
	// Shutdown stops it through cancel.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel = cancel
	s.wg.Go(func() { s.run(runCtx) })
	return nil
}

// Shutdown stops the background goroutine and logs out of vCenter.
func (s *vcenterSource) Shutdown(ctx context.Context) error {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()

	// Clear the session first, so that a second Shutdown does not log out again.
	sessions := s.sessions
	s.sessions = nil
	if sessions == nil {
		return nil
	}
	logoutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), logoutTimeout)
	defer cancel()
	if err := sessions.Logout(logoutCtx); err != nil {
		return fmt.Errorf("failed to log out of vCenter: %w", err)
	}
	return nil
}

// run loads the inventory and then refreshes it whenever vCenter reports a
// change. It runs until ctx is cancelled. If connecting, loading or watching
// fails, it waits and starts over, with a growing wait.
func (s *vcenterSource) run(ctx context.Context) {
	s.logger.Info("started the vCenter inventory source",
		zap.String("endpoint", s.cfg.Endpoint),
		zap.Duration("min_refresh_interval", s.cfg.MinRefreshInterval))
	defer func() {
		s.logger.Info("stopped the vCenter inventory source", zap.NamedError("reason", context.Cause(ctx)))
	}()

	delay := s.initialRetryDelay
	for {
		err := s.sync(ctx)
		if err == nil {
			var watching bool
			watching, err = s.waitForChanges(ctx)
			if watching {
				delay = s.initialRetryDelay
			}
			if err == nil {
				err = errors.New("the change watcher stopped")
			}
		}
		if ctx.Err() != nil {
			return
		}

		s.logger.Warn("the vCenter inventory is not up to date, retrying",
			zap.Error(err), zap.Duration("retry_in", delay))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, s.maxRetryDelay)
	}
}

// sync makes sure there is a session and reloads the inventory.
func (s *vcenterSource) sync(ctx context.Context) error {
	if err := s.ensureConnection(ctx); err != nil {
		return err
	}
	return s.refresh(ctx)
}

// ensureConnection reuses the current vCenter session while it is valid and logs
// in again only when it has expired. This is how the vCenter receiver does it, and
// it avoids leaving unused sessions behind on vCenter.
func (s *vcenterSource) ensureConnection(ctx context.Context) error {
	if s.sessions != nil {
		// SessionIsActive needs a privilege a read-only user lacks, so read the current
		// session instead. UserSession returns no error and no session when the session
		// has expired, and ManagedObjectNotFound when it no longer exists. Any other error
		// may be transient, so it is returned instead of logging in again and leaking the
		// session.
		callCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
		userSession, err := s.sessions.UserSession(callCtx)
		cancel()
		if err != nil && !fault.Is(err, &types.ManagedObjectNotFound{}) {
			return fmt.Errorf("failed to check the vCenter session: %w", err)
		}
		if userSession != nil {
			return nil
		}
	}
	return s.connect(ctx)
}

// connect opens a new vCenter session.
func (s *vcenterSource) connect(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()

	sdkURL, err := s.cfg.sdkURL()
	if err != nil {
		return err
	}

	soapClient := soap.NewClient(sdkURL, s.cfg.TLS.Insecure)
	tlsCfg, err := s.cfg.TLS.LoadTLSConfig(ctx)
	if err != nil {
		return err
	}
	if tlsCfg != nil {
		soapClient.DefaultTransport().TLSClientConfig = tlsCfg
	}

	client, err := vim25.NewClient(ctx, soapClient)
	if err != nil {
		return fmt.Errorf("failed to connect to vCenter: %w", err)
	}

	sessions := session.NewManager(client)
	if err = sessions.Login(ctx, url.UserPassword(s.cfg.Username, string(s.cfg.Password))); err != nil {
		return fmt.Errorf("failed to log in to vCenter: %w", err)
	}

	s.client = client
	s.sessions = sessions
	return nil
}

// refresh reads the whole inventory and replaces the snapshot. If reading fails
// the previous snapshot stays in use.
func (s *vcenterSource) refresh(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()

	snap, err := loadSnapshot(ctx, s.client)
	if err != nil {
		return fmt.Errorf("failed to load the vCenter inventory: %w", err)
	}
	s.snap.Store(snap)

	if !s.loaded {
		s.loaded = true
		s.logger.Info("loaded the vCenter inventory", zap.Int("keys", len(snap.byKey)))
	}
	s.logger.Debug("refreshed the vCenter inventory",
		zap.Int("keys", len(snap.byKey)),
		zap.Int("ambiguous_keys_skipped", snap.ambiguous))
	return nil
}

// waitForChanges blocks until ctx is cancelled or watching fails, and refreshes
// the snapshot on every change. Virtual machines, hosts, clusters, resource pools
// and datacenters are watched for the properties the inventory is built from. It
// reports whether the watch was established before it failed.
func (s *vcenterSource) waitForChanges(ctx context.Context) (watching bool, err error) {
	createCtx, cancelCreate := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancelCreate()
	v, err := view.NewManager(s.client).CreateContainerView(createCtx, s.client.ServiceContent.RootFolder,
		[]string{"VirtualMachine", "HostSystem", "ClusterComputeResource", "ResourcePool", "Datacenter"}, true)
	if err != nil {
		return false, err
	}
	// Best effort: vCenter drops the view when the session ends, so a failure here is harmless.
	defer func() { _ = v.Destroy(context.WithoutCancel(ctx)) }()

	filter := new(property.WaitFilter)
	filter.Spec.ObjectSet = []types.ObjectSpec{{
		Obj:  v.Reference(),
		Skip: new(true),
		SelectSet: []types.BaseSelectionSpec{
			&types.TraversalSpec{Type: v.Reference().Type, Path: "view"},
		},
	}}
	filter.Spec.PropSet = []types.PropertySpec{
		{Type: "VirtualMachine", PathSet: vmProperties},
		{Type: "HostSystem", PathSet: entityProperties},
		{Type: "ClusterComputeResource", PathSet: []string{"name"}},
		{Type: "ResourcePool", PathSet: []string{"name"}},
		{Type: "Datacenter", PathSet: []string{"name"}},
	}

	// The first batch is the current state, which sync already loaded.
	lastRefresh := time.Now()
	err = property.WaitForUpdates(ctx, property.DefaultCollector(s.client), filter, func([]types.ObjectUpdate) bool {
		if !watching {
			watching = true
			return false
		}
		// Changes that arrive while waiting are queued by vCenter and the refresh
		// below reads the latest state, so no change is lost.
		select {
		case <-ctx.Done():
			return true
		case <-time.After(time.Until(lastRefresh.Add(s.cfg.MinRefreshInterval))):
		}
		if refreshErr := s.refresh(ctx); refreshErr != nil {
			s.logger.Warn("failed to refresh the vCenter inventory, keeping the previous one", zap.Error(refreshErr))
		}
		lastRefresh = time.Now()
		return false
	})
	return watching, err
}
