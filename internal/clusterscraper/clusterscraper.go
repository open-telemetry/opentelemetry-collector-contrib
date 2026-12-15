// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package clusterscraper runs one set of scrapers per member of a database
// cluster. It discovers the members through a function the receiver provides,
// starts a scraperhelper controller for each one, and keeps that set in line
// with the cluster: members that join are started, members that leave are
// stopped, and a member whose endpoint changes is replaced.
//
// It is built only on the public scraperhelper API.
package clusterscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/clusterscraper"

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
)

// Member is one node of a cluster, as reported by the cluster itself.
type Member struct {
	// ID identifies the member across refreshes. It must be unique within the
	// cluster and should come from the server (for example a replica or
	// instance name), not from the collector configuration.
	ID string
	// Endpoint is where the member is reached. When it changes, scrapers for the
	// new endpoint are started, and the old ones are stopped once the new ones
	// are running. Until then the old ones keep running.
	Endpoint string
}

// DiscoverMembersFunc returns the current members of the cluster, usually by
// querying one seed connection. An error, or a list with no usable member (none
// with an ID), keeps the current members running. The context ends after the
// controller's timeout, capped at the refresh interval, or at Shutdown.
type DiscoverMembersFunc func(ctx context.Context) ([]Member, error)

// MemberScrapersFunc returns the scraperhelper options for one member,
// typically AddFactoryWithConfig with a config that points at member.Endpoint.
//
// The returned shutdown function may be nil. It runs after the member's
// scrapers have stopped and releases what they share, such as a connection
// pool. It also runs if the member's scrapers fail to start. Setting up and
// starting a member share one deadline, the same as discovery's, and Shutdown
// cancels a start in progress.
type MemberScrapersFunc func(ctx context.Context, member Member) ([]scraperhelper.ControllerOption, component.ShutdownFunc, error)

// Settings configures a cluster controller.
type Settings struct {
	// DiscoverMembers lists the cluster's members. Required.
	DiscoverMembers DiscoverMembersFunc
	// MemberScrapers creates the scrapers of one member. Required.
	MemberScrapers MemberScrapersFunc
	// RefreshInterval is how often DiscoverMembers is called after start.
	// Required, must be positive.
	RefreshInterval time.Duration
}

func (s Settings) validate() error {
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
