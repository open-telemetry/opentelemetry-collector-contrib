// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package clusterscraper runs one set of scrapers per member of a database
// cluster. It discovers the members through a function the receiver provides,
// starts a scraperhelper controller for each one, and keeps that set in line
// with the cluster: members that join are started, members that leave are
// stopped, and a member whose endpoint changes is replaced.
//
// Each member's data has one writer at a time. A member scrapes and publishes
// only after its Ready check passes. When a member moves, the old scrapers'
// scrapes are canceled before the new ones take over, and the old scrapers are
// stopped right after; data from an old scrape still in flight is dropped.
// Which member reports data that describes the whole cluster, so that it is
// not reported once per member, is up to the receiver.
//
// Replacing a member in place, the new scrapers taking over from the old ones,
// is for receivers whose member IDs are not their endpoints. A SQL Server
// replica keeps its name when an address override or its endpoint URL moves
// it. A receiver whose IDs are the endpoints, such as MongoDB, where the ID is
// the member's host and port, sees a member that moves as a new member, and
// only the Ready check before its first scrape applies.
//
// Start returns at once: discovery and the members' starts run in the
// background, and members start and stop concurrently, so one that does not
// answer holds up neither the collector's startup nor the other members.
// Every function the receiver provides must return when its context ends;
// one that does not holds up refreshes and Shutdown until it returns.
//
// Each member's scrapes are bounded by the controller config's timeout, or by
// its collection interval when the timeout is not set (zero or negative), so a
// member that stops answering cannot block its later scrapes.
//
// It is built only on the public scraperhelper API.
package clusterscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/clusterscraper"

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/collector/component"
)

// Member is one node of a cluster, as reported by the cluster itself.
type Member struct {
	// ID identifies the member across refreshes. It must be unique within the
	// cluster and should come from the server (for example a replica or
	// instance name), not from the collector configuration. It must not be a
	// role such as primary, which moves between members.
	ID string
	// Endpoint is where the member is reached. When it changes, scrapers for the
	// new endpoint are started and must pass the Ready check before they take
	// over; the old ones are stopped after that. See MemberScrapers.
	Endpoint string
}

// ErrIncompleteDiscovery marks a member list that does not include every
// member, for example one read during an election. DiscoverMembers returns
// the members it saw with an error that wraps it.
var ErrIncompleteDiscovery = errors.New("the member list is incomplete")

// DiscoverMembersFunc returns the current members of the cluster, usually by
// querying one seed connection.
//
// A list returned without error must be complete and authoritative: a running
// member that it does not include is stopped, and an empty list stops every
// member. When only part of the cluster is visible, return the members seen
// with an error wrapping ErrIncompleteDiscovery: they are started or updated,
// and no member is stopped. Any other error, or a non-empty list with no
// usable member (none with an ID), keeps the current members running
// unchanged.
//
// The context ends after the controller's timeout, capped at the refresh
// interval, or at Shutdown.
type DiscoverMembersFunc func(ctx context.Context) ([]Member, error)

// MemberScrapers is what a receiver supplies to scrape one member. S is
// scraper.Metrics for NewMetricsController and scraper.Logs for
// NewLogsController.
type MemberScrapers[S any] struct {
	// Type is the component type the scrapers report under, usually the
	// receiver's.
	Type component.Type
	// Scrapers scrape the member, typically over a connection to
	// member.Endpoint. When the member is stopped, the context of a scrape in
	// progress is canceled; a scrape that ignores it holds up the stop until it
	// returns.
	Scrapers []S
	// Ready runs after the scrapers have started and before they scrape: their
	// scrapes wait until it has passed. It must confirm that member.Endpoint answers and that
	// the server there is member.ID, because a scraper's Start often only
	// prepares a connection pool. If it fails, the member is not started (a
	// member whose endpoint changed keeps its current one) and is retried at the
	// next refresh. Required.
	Ready func(ctx context.Context) error
	// Shutdown may be nil. It runs after the scrapers have stopped and releases
	// what they share, such as a connection pool. It also runs if the member
	// fails to start.
	Shutdown component.ShutdownFunc
}

// MemberScrapersFunc returns the scrapers of one member. Setting up the
// member, starting its scrapers and its Ready check share one deadline, the
// same as discovery's, and Shutdown cancels a start in progress. Members are
// set up, started and stopped concurrently, so this function and each
// member's Ready and Shutdown functions must be safe to call concurrently for
// different members.
type MemberScrapersFunc[S any] func(ctx context.Context, member Member) (MemberScrapers[S], error)

// Settings configures a cluster controller. S is scraper.Metrics or
// scraper.Logs.
type Settings[S any] struct {
	// DiscoverMembers lists the cluster's members. Required.
	DiscoverMembers DiscoverMembersFunc
	// MemberScrapers creates the scrapers of one member. Required.
	MemberScrapers MemberScrapersFunc[S]
	// RefreshInterval is how often DiscoverMembers is called after start.
	// Required, must be positive.
	RefreshInterval time.Duration
}

func (s Settings[S]) validate() error {
	var errs []error
	if s.DiscoverMembers == nil {
		errs = append(errs, errors.New("DiscoverMembers must be set"))
	}
	if s.MemberScrapers == nil {
		errs = append(errs, errors.New("MemberScrapers must be set"))
	}
	if s.RefreshInterval <= 0 {
		errs = append(errs, errors.New("RefreshInterval must be positive"))
	}
	return errors.Join(errs...)
}
