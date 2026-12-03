// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver"

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/scraper"
	"go.opentelemetry.io/collector/scraper/scraperhelper"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver/internal/metadata"
)

// This file schedules log collection so that each collection can run on its own
// cadence.
//
// A scraper controller owns exactly one ticker, so a single controller can only
// drive one collection interval. Previously every log scraper shared one
// controller and the per-collection intervals were emulated by returning early
// from the scrape when not enough time had passed. That made the effective
// period a multiple of the receiver-level interval and made an interval shorter
// than it impossible to honour.
//
// Instead, collections are grouped by their resolved interval and each distinct
// interval gets its own controller. Collections that resolve to the same
// interval keep sharing a controller, so they are still scraped together and
// emitted in a single ConsumeLogs call. When nothing is overridden every
// collection resolves to the receiver-level interval, which yields exactly one
// controller and leaves the receiver behaving as it did before.
//
// Nothing here is specific to SQL Server; it is kept in this package until a
// second receiver needs it, at which point it can move to a shared module
// unchanged.

// logsCollection is one independently schedulable unit of log collection: a
// query that emits a related set of events on its own cadence. Events that are
// derived from another collection's query (db.server.query_plan from the top
// query rows, db.server.procedure_definition from the top procedure rows) are
// not collections of their own — they are emitted by the scraper that owns the
// query they are derived from.
type logsCollection struct {
	// name identifies the collection in logs and errors, e.g. "top_query".
	name string
	// interval is the already-resolved collection interval. It is always
	// positive; see Config.resolveCollectionInterval.
	interval time.Duration
	scraper  scraper.Logs
}

// buildLogsReceiver groups collections by their resolved collection interval and
// builds one scraper controller per distinct interval. A single controller is
// returned directly rather than wrapped, which is the common case where no
// collection overrides the receiver-level interval.
func buildLogsReceiver(
	base scraperhelper.ControllerConfig,
	params receiver.Settings,
	next consumer.Logs,
	collections []logsCollection,
) (receiver.Logs, error) {
	// No enabled collection still needs a controller: the receiver must satisfy
	// the component contract, and this matches the previous behaviour of
	// building a controller with no scrapers attached.
	if len(collections) == 0 {
		return scraperhelper.NewLogsController(&base, params, next)
	}

	byInterval := make(map[time.Duration][]logsCollection, len(collections))
	for _, c := range collections {
		byInterval[c.interval] = append(byInterval[c.interval], c)
	}

	// Sort so controller creation order, and therefore the stagger below, is
	// deterministic for a given config.
	intervals := slices.Sorted(maps.Keys(byInterval))
	smallest := intervals[0]

	controllers := make([]receiver.Logs, 0, len(intervals))
	for i, interval := range intervals {
		// ControllerConfig is a plain value struct, so this copy is safe and
		// leaves the receiver-level config untouched.
		cfg := base
		cfg.CollectionInterval = interval
		cfg.InitialDelay = base.InitialDelay + stagger(i, len(intervals), smallest)

		opts := make([]scraperhelper.ControllerOption, 0, len(byInterval[interval]))
		for _, c := range byInterval[interval] {
			opts = append(opts, logsScraperOption(c.scraper))
		}

		ctrl, err := scraperhelper.NewLogsController(&cfg, params, next, opts...)
		if err != nil {
			return nil, err
		}
		controllers = append(controllers, ctrl)
	}

	if len(controllers) == 1 {
		return controllers[0], nil
	}
	return &multiLogsController{controllers: controllers}, nil
}

// stagger returns the additional initial delay for the i-th controller. Tickers
// started at the same instant realign on every common multiple of their periods,
// which would bunch the collections into one burst of queries against the
// database. A controller applies its initial delay once and then holds a fixed
// period, so a one-off offset de-phases them for good. The offset is kept below
// the smallest interval so no collection is delayed past its own period.
func stagger(i, n int, smallest time.Duration) time.Duration {
	if i <= 0 || n <= 1 || smallest <= 0 {
		return 0
	}
	return time.Duration(i) * (smallest / time.Duration(n))
}

// logsScraperOption adapts an already-built scraper.Logs into a controller
// option. The factory ignores its arguments and hands back the same instance,
// because the scraper is constructed by the receiver rather than by the
// controller.
func logsScraperOption(s scraper.Logs) scraperhelper.ControllerOption {
	return scraperhelper.AddFactoryWithConfig(
		scraper.NewFactory(metadata.Type, nil,
			scraper.WithLogs(func(context.Context, scraper.Settings, component.Config) (scraper.Logs, error) {
				return s, nil
			}, component.StabilityLevelAlpha)), nil,
	)
}

// multiLogsController drives several scraper controllers as one receiver, so
// that collections on different intervals each get their own ticker.
type multiLogsController struct {
	controllers []receiver.Logs
	// started tracks the controllers that have been started, so a failed start
	// can be unwound and Shutdown never stops a controller twice.
	started []receiver.Logs
}

var _ receiver.Logs = (*multiLogsController)(nil)

// Start starts the controllers one at a time. Sequential start is required, not
// incidental: scrapers in different controllers can share state that is written
// during start, such as a credential provider resolved into a shared client
// factory. Once started, the controllers run concurrently.
func (m *multiLogsController) Start(ctx context.Context, host component.Host) error {
	for _, c := range m.controllers {
		if err := c.Start(ctx, host); err != nil {
			// Stop whatever is already running so its ticker goroutine does not
			// outlive the failed start.
			return errors.Join(err, m.shutdownStarted(ctx))
		}
		m.started = append(m.started, c)
	}
	return nil
}

func (m *multiLogsController) Shutdown(ctx context.Context) error {
	return m.shutdownStarted(ctx)
}

// shutdownStarted stops every controller that was started and clears the list,
// so that a Shutdown following a failed Start, or a second Shutdown, is a no-op.
// Stopping a controller twice would close an already-closed channel and panic.
func (m *multiLogsController) shutdownStarted(ctx context.Context) error {
	var errs []error
	for _, c := range m.started {
		errs = append(errs, c.Shutdown(ctx))
	}
	m.started = nil
	return errors.Join(errs...)
}
