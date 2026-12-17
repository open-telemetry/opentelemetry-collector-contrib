// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package healthcheck

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHandlerStatusTransitions(t *testing.T) {
	hc := New()
	handler := hc.Handler()
	checkStatus := func(want int) {
		t.Helper()
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
		require.Equal(t, want, resp.Code)
	}

	checkStatus(http.StatusServiceUnavailable)
	hc.Ready()
	checkStatus(http.StatusOK)
	hc.Set(Unavailable)
	checkStatus(http.StatusServiceUnavailable)
}
