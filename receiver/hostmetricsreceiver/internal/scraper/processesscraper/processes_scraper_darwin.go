// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package processesscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processesscraper"

import (
	"context"
	"os/exec"
)

// listProcesses reads every state with one ps call; gopsutil runs ps once per process.
func listProcesses(ctx context.Context) ([]proc, error) {
	out, err := exec.CommandContext(ctx, "ps", "-ax", "-o", "stat=").Output()
	if err != nil {
		return nil, err
	}
	return parsePsStates(out), nil
}
