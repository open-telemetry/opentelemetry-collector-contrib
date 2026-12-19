// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sentryexporter

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/exporter/exportertest"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/sentryexporter/internal/metadata"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func newTestEndpointState(tb testing.TB, transport http.RoundTripper) *endpointState {
	cfg := createDefaultConfig().(*Config)
	cfg.URL = "http://localhost"
	cfg.OrgSlug = "org"
	cfg.AuthToken = "token"

	state, err := newEndpointState(cfg, exportertest.NewNopSettings(metadata.Type))
	require.NoError(tb, err)
	tb.Cleanup(state.workerCancel)
	state.client = &http.Client{Transport: transport}
	return state
}

func TestSendOTLPDataGzipsBody(t *testing.T) {
	type recorded struct {
		encoding string
		body     []byte
	}
	var mu sync.Mutex
	requests := map[string]recorded{}

	state := newTestEndpointState(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		requests[req.URL.Path] = recorded{encoding: req.Header.Get("Content-Encoding"), body: body}
		mu.Unlock()
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}, nil
	}))

	// The traces and logs exporters share one endpointState, so sends overlap.
	const senders = 8
	payloads := make([][]byte, senders)
	var wg sync.WaitGroup
	for i := range senders {
		payloads[i] = bytes.Repeat([]byte("payload "+strconv.Itoa(i)+" "), 200*(i+1))
		wg.Go(func() {
			endpoint := "http://localhost/" + strconv.Itoa(i)
			assert.NoError(t, state.sendOTLPData(t.Context(), zap.NewNop(), "dsn", dataCategoryLog, endpoint, payloads[i], "auth"))
		})
	}
	wg.Wait()

	require.Len(t, requests, senders)
	for i, payload := range payloads {
		got := requests["/"+strconv.Itoa(i)]
		assert.Equal(t, "gzip", got.encoding)
		assert.Less(t, len(got.body), len(payload))

		reader, err := gzip.NewReader(bytes.NewReader(got.body))
		require.NoError(t, err)
		decompressed, err := io.ReadAll(reader)
		require.NoError(t, err)
		assert.Equal(t, payload, decompressed)
	}
}
