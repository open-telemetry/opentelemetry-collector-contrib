// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sdk

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension"
)

func telemetryAddress(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	intake := httptest.NewServer(handler)
	t.Cleanup(intake.Close)
	config := routeConfig()
	config.API.Site = "datadoghq.eu"
	rc := Route{Path: "/v0.7/config", Method: http.MethodPost, Timeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	server, err := New(extension.Settings{TelemetrySettings: componenttest.NewNopTelemetrySettings()}, config, rc)
	require.NoError(t, err)
	sdk := server.(*sdkServer)
	telemetry := sdk.routes[len(sdk.routes)-1].Component.(*instrumentationTelemetry)
	require.Equal(t, "https://instrumentation-telemetry-intake.datadoghq.eu/api/v2/apmtelemetry", telemetry.endpoint)
	telemetry.endpoint = intake.URL + "/api/v2/apmtelemetry"
	return startSDKServer(t, sdk)
}

func TestSDKTelemetryForwarding(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "gzip"}[compressed], func(t *testing.T) {
			payload := []byte(`{"request_type":"app-started","unknown":9007199254740993}`)
			address := telemetryAddress(t, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(payload, body) || r.URL.Path != "/api/v2/apmtelemetry" {
					t.Error("incorrect telemetry payload or destination")
				}
				if r.Header.Get("DD-API-KEY") != "collector-secret" || r.Header.Get("Authorization") != "" || r.Header.Get("DD-APPLICATION-KEY") != "" {
					t.Error("SDK credentials must be replaced with Collector credentials")
				}
				if r.Header.Get("DD-Telemetry-Request-Type") != "app-started" || r.Header.Get("Content-Encoding") != "" {
					t.Error("incorrect telemetry headers after decompression")
				}
				w.WriteHeader(http.StatusAccepted)
			})
			response, err := http.Get(address + "/info")
			require.NoError(t, err)
			var info struct{ Endpoints []string }
			require.NoError(t, json.NewDecoder(response.Body).Decode(&info))
			require.NoError(t, response.Body.Close())
			require.Equal(t, []string{"/v0.7/config", "/telemetry/proxy/"}, info.Endpoints)
			response, err = http.Post(address+"/v0.7/config", "application/json", strings.NewReader(`{}`))
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.Equal(t, http.StatusOK, response.StatusCode)

			var body bytes.Buffer
			if compressed {
				writer := gzip.NewWriter(&body)
				_, err = writer.Write(payload)
				require.NoError(t, err)
				require.NoError(t, writer.Close())
			} else {
				body.Write(payload)
			}
			req, err := http.NewRequest(http.MethodPost, address+telemetryPath, &body)
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("DD-API-KEY", "sdk-secret")
			req.Header.Set("Authorization", "Bearer sdk-secret")
			req.Header.Set("DD-APPLICATION-KEY", "sdk-secret")
			req.Header.Set("DD-Telemetry-Request-Type", "app-started")
			if compressed {
				req.Header.Set("Content-Encoding", "gzip")
			}
			response, err = http.DefaultClient.Do(req)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			require.Equal(t, http.StatusAccepted, response.StatusCode)
		})
	}
}

func TestSDKTelemetryIntakeErrors(t *testing.T) {
	for _, code := range []int{http.StatusTooManyRequests, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var calls atomic.Int32
			address := telemetryAddress(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "7")
				w.Header().Set("Location", "http://"+r.Host+"/redirected")
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "collector-secret")
			})
			response, err := http.Post(address+telemetryPath, "application/json", strings.NewReader(`{}`))
			require.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			require.NoError(t, err)
			require.NoError(t, response.Body.Close())
			want := code
			if code == http.StatusTemporaryRedirect {
				want = http.StatusBadGateway
			}
			require.Equal(t, want, response.StatusCode)
			require.Equal(t, "7", response.Header.Get("Retry-After"))
			require.Empty(t, response.Header.Get("Location"))
			require.NotContains(t, string(body), "collector-secret")
			require.Equal(t, int32(1), calls.Load())
		})
	}
}
