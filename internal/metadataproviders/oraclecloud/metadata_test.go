// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oraclecloud

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
)

/*
TestIsRunningOnOracleCloud_AuthorizationHeader
Verifies that every IsRunningOnOracleCloud probe sends the Authorization: Bearer Oracle header.
*/
func TestIsRunningOnOracleCloud_AuthorizationHeader(t *testing.T) {
	var seenAuthHeader string

	// Start a mock IMDS HTTP server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuthHeader = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK) // Probe expects 200 OK for "success"
	}))
	defer ts.Close()

	// Patch metadataEndpoint to point to our server just for this test.
	origEndpoint := metadataEndpoint
	metadataEndpoint = ts.URL
	defer func() { metadataEndpoint = origEndpoint }()

	ok := IsRunningOnOracleCloud(t.Context())
	assert.True(t, ok, "Probe should succeed against test server")
	assert.Equal(t, "Bearer Oracle", seenAuthHeader, "Authorization header must be present and correct")
}

// TestNewProvider verifies that NewProvider returns a non-nil provider.
func TestNewProvider(t *testing.T) {
	provider := NewProvider()
	assert.NotNil(t, provider)
}

// TestQueryEndpointFailed ensures that the provider returns an error
// when the OracleCloud IMDS endpoint replies with a non-OK status.
func TestQueryEndpointFailed(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()

	provider := &oraclecloudProviderImpl{
		endpoint: ts.URL,
		client:   &http.Client{},
	}

	_, err := provider.Metadata(t.Context())
	assert.Error(t, err)
}

// TestQueryEndpointMalformed ensures the provider returns an error
// when the OracleCloud IMDS endpoint returns malformed JSON.
func TestQueryEndpointMalformed(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := fmt.Fprintln(w, "{")
		assert.NoError(t, err)
	}))
	defer ts.Close()

	provider := &oraclecloudProviderImpl{
		endpoint: ts.URL,
		client:   &http.Client{},
	}

	_, err := provider.Metadata(t.Context())
	assert.Error(t, err)
}

// TestQueryEndpointCorrect validates that the provider correctly retrieves
// and parses the metadata from a well-formed IMDS endpoint.
func TestQueryEndpointCorrect(t *testing.T) {
	sentMetadata := &ComputeMetadata{
		HostID:             "ocid1.instance.oc1..aaaaaaa",
		HostDisplayName:    "my-instance",
		HostType:           "VM.Standard.E4.Flex",
		RegionID:           "us-ashburn-1",
		AvailabilityDomain: "AD-1",
		Metadata: InstanceMetadata{
			OKEClusterDisplayName: "my-oke-cluster",
			Realm:                 "oc1",
		},
	}
	marshalledMetadata, err := json.Marshal(sentMetadata)
	require.NoError(t, err)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err = w.Write(marshalledMetadata)
		assert.NoError(t, err)
	}))
	defer ts.Close()

	provider := &oraclecloudProviderImpl{
		endpoint: ts.URL,
		client:   &http.Client{},
	}

	recvMetadata, err := provider.Metadata(t.Context())

	require.NoError(t, err)
	assert.Equal(t, *sentMetadata, *recvMetadata)
}

func TestQueryEndpointSizeLimit(t *testing.T) {
	for _, tt := range []struct {
		name    string
		size    int
		wantErr bool
	}{
		{name: "at limit", size: maxResponseSize},
		{name: "over limit", size: maxResponseSize + 1, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			value := strings.Repeat("a", tt.size-len(`{"displayName":""}`))
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"displayName":"%s"}`, value)
			}))
			defer ts.Close()
			provider := &oraclecloudProviderImpl{endpoint: ts.URL, client: &http.Client{}}

			metadata, err := provider.Metadata(t.Context())
			if tt.wantErr {
				require.ErrorIs(t, err, boundedio.ErrTooLarge)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, value, metadata.HostDisplayName)
		})
	}
}
