// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package podmanreceiver

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"golang.org/x/crypto/ssh/agent"
)

func TestNewPodmanConnectionUnsupported(t *testing.T) {
	logger := zap.NewNop()
	c, err := newPodmanConnection(logger, "xyz://hello", "", "")
	assert.EqualError(t, err, `unable to create connection. "xyz" is not a supported schema`)
	assert.Nil(t, c)
}

func TestNewPodmanConnectionUnix(t *testing.T) {
	tmpDir := t.TempDir()

	socketPath := filepath.Join(tmpDir, "test.sock")
	l, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	logger := zap.NewNop()
	c, err := newPodmanConnection(logger, "unix:///"+socketPath, "", "")
	assert.NoError(t, err)
	assert.NotNil(t, c)

	tr, ok := c.Transport.(*http.Transport)
	assert.True(t, ok)
	assert.True(t, tr.DisableCompression)
	conn, err := tr.DialContext(t.Context(), "", "")
	assert.NoError(t, err)
	assert.Equal(t, socketPath, conn.RemoteAddr().String())
}

func TestNewPodmanConnectionSSH(t *testing.T) {
	// We only test that the connection tries to connect over SSH.
	// Actual SSH connection to podman should be tested in an integration test if desired.
	logger := zap.NewNop()
	c, err := newPodmanConnection(logger, "ssh://otel-test-podman-server", "", "")
	assert.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "connection to bastion host (ssh://otel-test-podman-server) failed:"))
	assert.Nil(t, c)
}

func TestNewPodmanConnectionSSHAgentClosed(t *testing.T) {
	// Serve an in-memory ssh-agent and check that the connection to it is
	// closed even when the SSH connection fails. A leaked agent connection
	// is reported by goleak in TestMain.
	// Intentionally avoid t.TempDir here because unix socket paths must stay
	// short on some platforms.
	tmpDir, err := os.MkdirTemp("", "") //nolint:usetesting
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, os.RemoveAll(tmpDir))
	})

	socketPath := filepath.Join(tmpDir, "agent.sock")
	l, err := net.Listen("unix", socketPath)
	require.NoError(t, err)
	defer l.Close()

	keyring := agent.NewKeyring()
	go func() {
		for {
			conn, acceptErr := l.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = agent.ServeAgent(keyring, conn)
			}()
		}
	}()

	t.Setenv("SSH_AUTH_SOCK", socketPath)

	logger := zap.NewNop()
	c, err := newPodmanConnection(logger, "ssh://otel-test-podman-server", "", "")
	assert.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "connection to bastion host (ssh://otel-test-podman-server) failed:"))
	assert.Nil(t, c)
}
