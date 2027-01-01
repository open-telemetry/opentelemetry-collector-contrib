// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redisreceiver

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var _ client = (*fakeClient)(nil)

type fakeClient struct{}

func newFakeClient() *fakeClient {
	return &fakeClient{}
}

func (fakeClient) delimiter() string {
	if runtime.GOOS == "windows" {
		return "\r\n"
	}

	return "\n"
}

func (fakeClient) retrieveInfo() (string, error) {
	return readFile("info")
}

func (fakeClient) retrieveClusterInfo() (string, error) {
	return readFile("cluster_info")
}

func (fakeClient) close() error {
	return nil
}

// standaloneClient wraps fakeClient but reports cluster mode disabled, and tracks whether
// retrieveClusterInfo was called, to test that CLUSTER INFO is never attempted against a
// standalone (non-cluster) server.
type standaloneClient struct {
	fakeClient
	clusterInfoCalled bool
}

func (standaloneClient) retrieveInfo() (string, error) {
	return "cluster_enabled:0", nil
}

func (c *standaloneClient) retrieveClusterInfo() (string, error) {
	c.clusterInfoCalled = true
	return readFile("cluster_info")
}

// clusterClient wraps fakeClient but serves INFO as a cluster node reports it
// (testdata/info_cluster.txt), leaving fakeClient's standalone fixture untouched.
type clusterClient struct {
	fakeClient
}

func (clusterClient) retrieveInfo() (string, error) {
	return readFile("info_cluster")
}

// trackingClient wraps clusterClient but tracks whether retrieveClusterInfo was called,
// to test that CLUSTER INFO is skipped when no metric sourced from it is enabled,
// even though the server is a cluster node.
type trackingClient struct {
	clusterClient
	clusterInfoCalled bool
}

func (c *trackingClient) retrieveClusterInfo() (string, error) {
	c.clusterInfoCalled = true
	return c.clusterClient.retrieveClusterInfo()
}

// failingClusterInfoClient wraps clusterClient but fails CLUSTER INFO, as happens when
// an ACL or a managed service blocks the command.
type failingClusterInfoClient struct {
	clusterClient
}

func (failingClusterInfoClient) retrieveClusterInfo() (string, error) {
	return "", errors.New("NOPERM this user has no permissions to run the 'cluster|info' command")
}

func readFile(fname string) (string, error) {
	file, err := os.ReadFile(filepath.Join("testdata", fname+".txt"))
	if err != nil {
		return "", err
	}
	return string(file), nil
}

func TestRetrieveInfo(t *testing.T) {
	g := fakeClient{}
	res, err := g.retrieveInfo()
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(res, "# Server"))
}
