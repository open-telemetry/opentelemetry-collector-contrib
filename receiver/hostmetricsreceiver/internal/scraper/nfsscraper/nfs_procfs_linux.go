// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package nfsscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver/internal/scraper/nfsscraper"

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/shirou/gopsutil/v4/common"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/gopsutilenv"
)

const (
	// defaultProcDir is where procfs is read from unless root_path or HOST_PROC relocate it.
	defaultProcDir = "/proc"

	// Names of the NFS client and NFS server statistics files in the net/rpc directory of procfs.
	nfsStatsFileName  = "nfs"
	nfsdStatsFileName = "nfsd"
)

// rpcStatsPaths returns the paths to try, in order, for the statistics file name
// (nfsStatsFileName or nfsdStatsFileName) in the net/rpc directory of procfs.
//
// The location of procfs follows the receiver's root_path setting and the HOST_PROC environment
// variable, as it does for the other scrapers.
//
// <proc>/net is a symbolic link to <proc>/self/net: it always leads to the network namespace of
// the process that reads it, even when <proc> is the host's procfs mounted into a container.
// Since Linux 6.9, and in the stable kernels that carry the same change, the NFS statistics are
// kept per network namespace. Before that, the files exist only in the initial network
// namespace. Either way, a Collector in a container with its own network namespace does not
// find the host's statistics below <proc>/net.
//
// <proc>/1/net leads to the network namespace of PID 1 of that procfs instead, which for the
// host's procfs is the host's own network namespace. When procfs has been relocated, that path
// is therefore tried first. The default /proc is read as before.
func rpcStatsPaths(ctx context.Context, name string) []string {
	procDir := gopsutilenv.GetEnvWithContext(ctx, string(common.HostProcEnvKey), defaultProcDir)
	ownNamespace := filepath.Join(procDir, "net", "rpc", name)
	if filepath.Clean(procDir) == defaultProcDir {
		return []string{ownNamespace}
	}
	return []string{filepath.Join(procDir, "1", "net", "rpc", name), ownNamespace}
}

// openRPCStatsFile opens the first of the rpcStatsPaths that can be opened. The path through
// PID 1 can be missing or unreadable (a procfs mounted with hidepid, or a directory that only
// holds copies of procfs files), in which case the path through <proc>/net is used.
func openRPCStatsFile(ctx context.Context, name string) (*os.File, error) {
	var errs error
	for _, path := range rpcStatsPaths(ctx, name) {
		f, err := os.Open(path)
		if err == nil {
			return f, nil
		}
		errs = errors.Join(errs, err)
	}
	return nil, errs
}
