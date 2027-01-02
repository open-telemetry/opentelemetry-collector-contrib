// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dimensions

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
)

func TestSendRequestBoundsReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2*maxResponseBodySize))
	}))
	defer srv.Close()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, srv.URL, http.NoBody)
	require.NoError(t, err)
	body, statusCode, err := sendRequest(srv.Client(), req)
	require.ErrorIs(t, err, boundedio.ErrTooLarge)
	assert.Equal(t, http.StatusBadRequest, statusCode)
	assert.Len(t, body, maxResponseBodySize)
}
