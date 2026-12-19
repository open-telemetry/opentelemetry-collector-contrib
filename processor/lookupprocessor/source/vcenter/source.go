// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package vcenter provides a lookup source that maps virtual machine
// identities to their vSphere placement (ESXi host, cluster, datacenter, ...).
package vcenter // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/vcenter"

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
	"github.com/vmware/govmomi/vim25/methods"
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

	// defaultMaxWatchWait is how long one request waits for inventory changes on vCenter.
	// A request that ends without a change is simply repeated. The limit makes a connection
	// that was dropped silently (for example by a firewall) fail instead of waiting forever.
	defaultMaxWatchWait = time.Minute

	// cleanupTimeout bounds best-effort calls that release resources on vCenter,
	// such as logging out or destroying a view, so an unresponsive vCenter cannot block them.
	cleanupTimeout = 5 * time.Second
)

// NewFactory creates the factory of the vcenter lookup source.
func NewFactory() lookupsource.SourceFactory {
	return lookupsource.NewSourceFactory(sourceType, createDefaultConfig, createSource)
}

func createDefaultConfig() lookupsource.SourceConfig {
	return &Config{
		MinRefreshInterval:     time.Minute,
		Timeout:                30 * time.Second,
		WaitForMetadataTimeout: 30 * time.Second,
	}
}

func createSource(_ context.Context, settings lookupsource.CreateSettings, cfg lookupsource.SourceConfig) (lookupsource.Source, error) {
	return &vcenterSource{
		cfg:               cfg.(*Config),
		logger:            settings.TelemetrySettings.Logger,
		initialRetryDelay: initialRetryDelay,
		maxRetryDelay:     maxRetryDelay,
		maxWatchWait:      defaultMaxWatchWait,
		cleanupTimeout:    cleanupTimeout,
		ready:             make(chan struct{}),
	}, nil
}

// vcenterSource keeps an in-memory copy of the vCenter inventory. Lookups only
// read that copy and never call vCenter.
type vcenterSource struct {
	cfg    *Config
	logger *zap.Logger

	// These bound the wait between retries, one wait for changes, and the cleanup calls.
	// They are fields so tests can shorten them.
	initialRetryDelay time.Duration
	maxRetryDelay     time.Duration
	maxWatchWait      time.Duration
	cleanupTimeout    time.Duration

	snap atomic.Pointer[snapshot]

	// client and sessions are only used by the goroutine started in Start. Shutdown
	// reads them after that goroutine has stopped.
	client   *vim25.Client
	sessions *session.Manager
	// loaded is true once the first inventory load succeeded. Only that goroutine uses it.
	loaded bool
	// ready is closed when the first inventory load succeeded.
	ready chan struct{}
	// lastError is the message of the latest failure, to explain why Start gave up waiting.
	lastError atomic.Value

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

// Start connects to vCenter, loads the inventory and keeps it up to date, all in a
// background goroutine. By default it returns right away. Until the first load
// succeeds, lookups find nothing and telemetry passes through unchanged, so an
// unreachable vCenter does not stop the collector from starting. With
// wait_for_metadata it waits for the first load and fails if that takes too long.
func (s *vcenterSource) Start(ctx context.Context, _ component.Host) error {
	// The goroutine outlives Start, so it must not stop when Start's context ends.
	// Shutdown stops it through cancel.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel = cancel
	s.wg.Go(func() { s.run(runCtx) })

	if !s.cfg.WaitForMetadata {
		return nil
	}

	timer := time.NewTimer(s.cfg.WaitForMetadataTimeout)
	defer timer.Stop()
	var waitErr error
	select {
	case <-s.ready:
		return nil
	case <-timer.C:
		waitErr = fmt.Errorf("the vCenter inventory was not loaded within %s", s.cfg.WaitForMetadataTimeout)
	case <-ctx.Done():
		waitErr = fmt.Errorf("stopped while waiting for the vCenter inventory: %w", ctx.Err())
	}
	if last, ok := s.lastError.Load().(string); ok {
		waitErr = fmt.Errorf("%w: %s", waitErr, last)
	}
	// The collector does not call Shutdown for a component that failed to start.
	_ = s.Shutdown(ctx) //nolint:errcheck // best effort, the start error is returned instead
	return waitErr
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
	logoutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cleanupTimeout)
	defer cancel()
	if err := sessions.Logout(logoutCtx); err != nil {
		return fmt.Errorf("failed to log out of vCenter: %w", err)
	}
	return nil
}

// run keeps the inventory up to date until ctx is cancelled. It connects to vCenter,
// loads the inventory and refreshes it whenever vCenter reports a change. If any of
// that fails, it waits and starts over, with a growing wait.
func (s *vcenterSource) run(ctx context.Context) {
	s.logger.Info("started the vCenter inventory source",
		zap.String("endpoint", s.cfg.Endpoint),
		zap.Duration("min_refresh_interval", s.cfg.MinRefreshInterval))
	defer func() {
		s.logger.Info("stopped the vCenter inventory source", zap.NamedError("reason", context.Cause(ctx)))
	}()

	if u, err := url.Parse(s.cfg.Endpoint); err == nil && u.Scheme == "http" {
		s.logger.Warn("the vCenter endpoint uses http, so the username and password are sent unencrypted; use https",
			zap.String("endpoint", s.cfg.Endpoint))
	}

	delay := s.initialRetryDelay
	for {
		err := s.ensureConnection(ctx)
		if err == nil {
			// watch only returns when something went wrong or ctx was cancelled.
			var loaded bool
			loaded, err = s.watch(ctx)
			if loaded {
				delay = s.initialRetryDelay
			}
		}
		if ctx.Err() != nil {
			return
		}

		s.lastError.Store(err.Error())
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
		close(s.ready)
		// Keys shared by several virtual machines are left out, so tell the operator once.
		fields := []zap.Field{
			zap.Int("keys", len(snap.byKey)),
			zap.Int("ambiguous_keys_skipped", snap.ambiguous),
		}
		if len(snap.ambiguousExamples) > 0 {
			fields = append(fields, zap.Strings("ambiguous_key_examples", snap.ambiguousExamples))
		}
		s.logger.Info("loaded the vCenter inventory", fields...)
	}
	s.logger.Debug("refreshed the vCenter inventory",
		zap.Int("keys", len(snap.byKey)),
		zap.Int("ambiguous_keys_skipped", snap.ambiguous))
	return nil
}

// watch loads the inventory and keeps it up to date. It always returns an error,
// either because ctx was cancelled or because something failed and the caller must
// start over. It reports whether the first load succeeded, so the caller can tell a
// source that worked for a while from one that never did.
//
// Steps:
//  1. Ask vCenter to report changes. This is done before loading, so a change that
//     happens while loading is reported afterwards and cannot be missed.
//  2. Load the inventory.
//  3. Wait for changes and reload on each one, at most once per min_refresh_interval.
//
// If a reload fails, watch returns. vCenter reports a change only once, so the
// caller has to start over to get a fresh load instead of waiting for the next change.
func (s *vcenterSource) watch(ctx context.Context) (loaded bool, _ error) {
	setupCtx, cancelSetup := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancelSetup()

	v, err := view.NewManager(s.client).CreateContainerView(setupCtx, s.client.ServiceContent.RootFolder,
		[]string{"VirtualMachine", "HostSystem", "ClusterComputeResource", "ResourcePool", "Datacenter"}, true)
	if err != nil {
		return false, err
	}
	defer destroyView(ctx, v, s.cleanupTimeout)

	// A collector of our own is used, because the helper of the library cancels the wait
	// and destroys the collector without a time limit, which could block Shutdown.
	pc, err := property.DefaultCollector(s.client).Create(setupCtx)
	if err != nil {
		return false, err
	}
	defer func() {
		// Destroying the collector releases the filter on vCenter, and with it any wait left over from a cancelled call.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cleanupTimeout)
		defer cancel()
		_ = pc.Destroy(cleanupCtx) //nolint:errcheck // best effort, vCenter drops the filter when the session ends
	}()

	_, err = pc.CreateFilter(setupCtx, types.CreateFilter{Spec: types.PropertyFilterSpec{
		ObjectSet: []types.ObjectSpec{{
			Obj:  v.Reference(),
			Skip: new(true),
			SelectSet: []types.BaseSelectionSpec{
				&types.TraversalSpec{Type: v.Reference().Type, Path: "view"},
			},
		}},
		PropSet: []types.PropertySpec{
			{Type: "VirtualMachine", PathSet: vmProperties},
			{Type: "HostSystem", PathSet: entityProperties},
			{Type: "ClusterComputeResource", PathSet: []string{"name"}},
			{Type: "ResourcePool", PathSet: []string{"name"}},
			{Type: "Datacenter", PathSet: []string{"name"}},
		},
	}})
	if err != nil {
		return false, err
	}

	// The first answer describes the current state of the whole inventory. It is only
	// needed to get the version to continue from, because the load below reads the state itself.
	version, err := s.skipCurrentState(ctx, pc)
	if err != nil {
		return false, err
	}

	if refreshErr := s.refresh(ctx); refreshErr != nil {
		return false, refreshErr
	}
	lastRefresh := time.Now()

	for {
		update, pollErr := s.nextUpdate(ctx, pc, version, s.maxWatchWait)
		if pollErr != nil {
			return true, pollErr
		}
		if update == nil {
			// No change within the wait. Ask again.
			continue
		}
		version = update.Version
		if update.Truncated != nil && *update.Truncated {
			// vCenter has more changes of this batch. Read them all before reloading.
			continue
		}

		// A burst of changes (for example many vMotions) causes one reload.
		if sleepErr := sleepUntil(ctx, lastRefresh.Add(s.cfg.MinRefreshInterval)); sleepErr != nil {
			return true, sleepErr
		}
		if refreshErr := s.refresh(ctx); refreshErr != nil {
			return true, refreshErr
		}
		lastRefresh = time.Now()
	}
}

// skipCurrentState reads the current state of the watched inventory, which vCenter
// sends first, and returns the version to continue from.
func (s *vcenterSource) skipCurrentState(ctx context.Context, pc *property.Collector) (string, error) {
	version := ""
	for {
		update, err := s.nextUpdate(ctx, pc, version, 0)
		if err != nil {
			return "", err
		}
		if update == nil {
			return "", errors.New("vCenter did not report the current state of the inventory")
		}
		version = update.Version
		if update.Truncated == nil || !*update.Truncated {
			return version, nil
		}
	}
}

// nextUpdate asks vCenter for the changes since version. With a maxWait it returns
// nil when nothing changed during that time. Without one, it expects an answer
// right away. The call is also limited on our side, so a connection that went
// silent ends with an error instead of waiting forever.
func (s *vcenterSource) nextUpdate(ctx context.Context, pc *property.Collector, version string, maxWait time.Duration) (*types.UpdateSet, error) {
	req := types.WaitForUpdatesEx{This: pc.Reference(), Version: version}
	limit := s.cfg.Timeout
	if maxWait > 0 {
		seconds := int32(max(maxWait/time.Second, 1))
		req.Options = &types.WaitOptions{MaxWaitSeconds: &seconds}
		limit += time.Duration(seconds) * time.Second
	}

	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	res, err := methods.WaitForUpdatesEx(ctx, s.client, &req)
	if err != nil {
		return nil, err
	}
	return res.Returnval, nil
}

// sleepUntil waits until t, or returns early with an error if ctx is cancelled.
func sleepUntil(ctx context.Context, t time.Time) error {
	d := time.Until(t)
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
