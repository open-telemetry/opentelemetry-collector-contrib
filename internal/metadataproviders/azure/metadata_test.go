// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azure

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

func TestNewProvider(t *testing.T) {
	provider := NewProvider()
	assert.NotNil(t, provider)
}

func TestQueryEndpointFailed(t *testing.T) {
	ts := httptest.NewServer(http.NotFoundHandler())
	defer ts.Close()

	provider := &azureProviderImpl{
		endpoint: ts.URL,
		client:   &http.Client{},
	}

	_, err := provider.Metadata(t.Context())
	assert.Error(t, err)
}

func TestQueryEndpointMalformed(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := fmt.Fprintln(w, "{")
		assert.NoError(t, err)
	}))
	defer ts.Close()

	provider := &azureProviderImpl{
		endpoint: ts.URL,
		client:   &http.Client{},
	}

	_, err := provider.Metadata(t.Context())
	assert.Error(t, err)
}

func TestQueryEndpointCorrect(t *testing.T) {
	sentMetadata := &ComputeMetadata{
		Location:          "location",
		Name:              "name",
		VMID:              "vmID",
		VMSize:            "vmSize",
		SubscriptionID:    "subscriptionID",
		ResourceGroupName: "resourceGroup",
		AvailabilityZone:  "availabilityZone",
		OSProfile: OSProfile{
			ComputerName: "computerName",
		},
		TagsList: []ComputeTagsListMetadata{
			{
				Name:  "tag1",
				Value: "value1",
			},
		},
	}
	marshalledMetadata, err := json.Marshal(sentMetadata)
	require.NoError(t, err)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err = w.Write(marshalledMetadata)
		assert.NoError(t, err)
	}))
	defer ts.Close()

	provider := &azureProviderImpl{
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
			value := strings.Repeat("a", tt.size-len(`{"name":""}`))
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"name":"%s"}`, value)
			}))
			defer ts.Close()
			provider := &azureProviderImpl{endpoint: ts.URL, client: &http.Client{}}

			metadata, err := provider.Metadata(t.Context())
			if tt.wantErr {
				require.ErrorIs(t, err, boundedio.ErrTooLarge)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, value, metadata.Name)
		})
	}
}
