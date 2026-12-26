// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package transport // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/statsdreceiver/internal/transport"

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"

	"go.opentelemetry.io/collector/consumer"
)

// maxLineSize bounds how many bytes handleTCPConn buffers while waiting for
// a newline. It matches the max UDP/UDS packet body size the packet-based
// transports already treat as one message's ceiling (see packet_server.go),
// so a TCP client that never sends '\n' can't grow the per-connection
// remainder buffer without limit.
const maxLineSize = 65527

type tcpServer struct {
	listener  net.Listener
	wg        sync.WaitGroup
	transport Transport

	mu     sync.Mutex // guards conns and closed
	conns  map[net.Conn]struct{}
	closed bool
}

// Ensure that Server is implemented on TCP Server.
var _ Server = (*tcpServer)(nil)

// NewTCPServer creates a transport.Server using TCP as its transport.
func NewTCPServer(transport Transport, address string) (Server, error) {
	var tsrv tcpServer
	var err error

	if !transport.IsStreamTransport() {
		return nil, fmt.Errorf("NewTCPServer with %s: %w", transport.String(), ErrUnsupportedStreamTransport)
	}

	tsrv.transport = transport
	tsrv.conns = make(map[net.Conn]struct{})
	tsrv.listener, err = net.Listen(transport.String(), address)
	if err != nil {
		return nil, fmt.Errorf("starting to listen %s socket: %w", transport.String(), err)
	}

	return &tsrv, nil
}

// ListenAndServe starts the server ready to receive metrics.
func (t *tcpServer) ListenAndServe(nextConsumer consumer.Metrics, reporter Reporter, transferChan chan<- Metric) error {
	if nextConsumer == nil || reporter == nil {
		return errNilListenAndServeParameters
	}

	for {
		conn, err := t.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			reporter.OnDebugf("TCP Transport - Accept error: %v", err)
			continue
		}

		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			conn.Close()
			continue
		}
		t.conns[conn] = struct{}{}
		t.wg.Go(func() {
			handleTCPConn(conn, reporter, transferChan)
			t.mu.Lock()
			delete(t.conns, conn)
			t.mu.Unlock()
		})
		t.mu.Unlock()
	}
}

// handleTCPConn is helper that parses the buffer and split it line by line to be parsed upstream.
func handleTCPConn(c net.Conn, reporter Reporter, transferChan chan<- Metric) {
	defer c.Close()
	payload := make([]byte, 4096)
	var remainder []byte
	for {
		n, err := c.Read(payload)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				reporter.OnDebugf("TCP transport (%s) Error reading payload: %v", c.LocalAddr(), err)
			}
			return
		}
		buf := bytes.NewBuffer(append(remainder, payload[0:n]...))
		for {
			bytes, err := buf.ReadBytes(byte('\n'))
			if errors.Is(err, io.EOF) {
				if len(bytes) > maxLineSize {
					reporter.OnDebugf("TCP transport (%s): line exceeded %d bytes without a newline, closing connection", c.LocalAddr(), maxLineSize)
					return
				}
				// Always replace remainder with what ReadBytes returned on this
				// EOF, including when it's empty. If the buffer's last line ended
				// exactly at a '\n', bytes is empty here and remainder must be
				// cleared to nil - otherwise a stale partial line from an earlier
				// read would survive and get re-prepended (and duplicated) on the
				// next outer iteration.
				remainder = bytes
				break
			}
			line := strings.TrimSpace(string(bytes))
			if line != "" {
				transferChan <- Metric{line, c.RemoteAddr()}
			}
		}
	}
}

// Close closes the listener and any open connections, then waits for their handlers to return.
func (t *tcpServer) Close() error {
	err := t.listener.Close()
	t.mu.Lock()
	t.closed = true
	for conn := range t.conns {
		conn.Close()
	}
	t.mu.Unlock()
	t.wg.Wait()
	return err
}
