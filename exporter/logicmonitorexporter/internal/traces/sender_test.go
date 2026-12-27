// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package traces

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	lmsdktraces "github.com/logicmonitor/lm-data-sdk-go/api/traces"
	"github.com/logicmonitor/lm-data-sdk-go/utils"
	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/pdata/testdata"
	"go.uber.org/zap"
)

func TestSendTraces(t *testing.T) {
	authParams := utils.AuthParams{
		AccessID:    "testId",
		AccessKey:   "test-key-at-least-14-bytes",
		BearerToken: "testToken",
	}
	t.Run("should not return error", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			response := lmsdktraces.LMTraceIngestResponse{
				Success: true,
				Message: "Accepted",
			}
			w.WriteHeader(http.StatusAccepted)
			assert.NoError(t, json.NewEncoder(w).Encode(&response))
		}))
		defer ts.Close()

		ctx, cancel := context.WithCancel(t.Context())

		sender, err := NewSender(ctx, ts.URL, ts.Client(), authParams, zap.NewNop())
		assert.NoError(t, err)

		err = sender.SendTraces(ctx, testdata.GenerateTraces(1))
		cancel()
		assert.NoError(t, err)
	})

	t.Run("should return permanent failure error", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			response := lmsdktraces.LMTraceIngestResponse{
				Success: false,
				Message: "The request is invalid. For example, it may be missing headers or the request body is incorrectly formatted.",
			}
			w.WriteHeader(http.StatusBadRequest)
			assert.NoError(t, json.NewEncoder(w).Encode(&response))
		}))
		defer ts.Close()

		ctx, cancel := context.WithCancel(t.Context())

		sender, err := NewSender(ctx, ts.URL, ts.Client(), authParams, zap.NewNop())
		assert.NoError(t, err)

		err = sender.SendTraces(ctx, testdata.GenerateTraces(1))
		cancel()
		assert.Error(t, err)
		assert.True(t, consumererror.IsPermanent(err))
	})

	t.Run("should not return permanent failure error", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			response := lmsdktraces.LMTraceIngestResponse{
				Success: false,
				Message: "A dependency failed to respond within a reasonable time.",
			}
			w.WriteHeader(http.StatusBadGateway)
			assert.NoError(t, json.NewEncoder(w).Encode(&response))
		}))
		defer ts.Close()

		ctx, cancel := context.WithCancel(t.Context())

		sender, err := NewSender(ctx, ts.URL, ts.Client(), authParams, zap.NewNop())
		assert.NoError(t, err)

		err = sender.SendTraces(ctx, testdata.GenerateTraces(1))
		cancel()
		assert.Error(t, err)
		assert.False(t, consumererror.IsPermanent(err))
	})
	t.Run("should return retryable error when the connection is closed without a response", func(t *testing.T) {
		ts := newConnectionClosingServer(t)
		defer ts.Close()

		ctx, cancel := context.WithCancel(t.Context())

		sender, err := NewSender(ctx, ts.URL, ts.Client(), authParams, zap.NewNop())
		assert.NoError(t, err)

		err = sender.SendTraces(ctx, testdata.GenerateTraces(1))
		cancel()
		assert.ErrorIs(t, err, io.EOF)
		assert.False(t, consumererror.IsPermanent(err))
	})

	t.Run("should return retryable error when the connection is reset", func(t *testing.T) {
		ts := newConnectionResettingServer(t)
		defer ts.Close()

		ctx, cancel := context.WithCancel(t.Context())

		sender, err := NewSender(ctx, ts.URL, ts.Client(), authParams, zap.NewNop())
		assert.NoError(t, err)

		err = sender.SendTraces(ctx, testdata.GenerateTraces(1))
		cancel()
		var opErr *net.OpError
		assert.ErrorAs(t, err, &opErr)
		assert.False(t, consumererror.IsPermanent(err))
	})

	t.Run("should return permanent failure error when the server certificate is not trusted", func(t *testing.T) {
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
		}))
		defer ts.Close()

		ctx, cancel := context.WithCancel(t.Context())

		sender, err := NewSender(ctx, ts.URL, &http.Client{}, authParams, zap.NewNop())
		assert.NoError(t, err)

		err = sender.SendTraces(ctx, testdata.GenerateTraces(1))
		cancel()
		assert.Error(t, err)
		assert.True(t, consumererror.IsPermanent(err))
	})
}

func newConnectionResettingServer(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !assert.True(t, ok) {
			return
		}
		conn, _, err := hj.Hijack()
		if !assert.NoError(t, err) {
			return
		}
		// Closing with a zero linger sends a TCP reset instead of a normal close.
		if tcpConn, ok := conn.(*net.TCPConn); assert.True(t, ok) {
			assert.NoError(t, tcpConn.SetLinger(0))
		}
		assert.NoError(t, conn.Close())
	}))
}

func newConnectionClosingServer(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !assert.True(t, ok) {
			return
		}
		conn, _, err := hj.Hijack()
		if assert.NoError(t, err) {
			assert.NoError(t, conn.Close())
		}
	}))
}
