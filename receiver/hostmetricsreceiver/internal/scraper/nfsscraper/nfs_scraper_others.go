// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package nfsscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/nfsscraper"

import "context"

func getOSNfsStats(context.Context) (*nfsStats, error) {
	return nil, nil
}

func getOSNfsdStats(context.Context) (*nfsdStats, error) {
	return nil, nil
}

func CanScrapeAll() bool {
	return false
}
