// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package processesscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/processesscraper"

import (
	"bytes"

	"github.com/shirou/gopsutil/v4/process"
)

var psStateToStatus = map[byte]string{
	'I': process.Idle,
	'R': process.Running,
	'S': process.Sleep,
	'T': process.Stop,
	'U': process.Blocked,
	'Z': process.Zombie,
}

type psProc string

func (p psProc) Status() ([]string, error) {
	return []string{string(p)}, nil
}

// parsePsStates reads `ps -o stat=` output, one process per line.
func parsePsStates(out []byte) []proc {
	var procs []proc
	for line := range bytes.Lines(out) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		procs = append(procs, psProc(psStateToStatus[line[0]]))
	}
	return procs
}
