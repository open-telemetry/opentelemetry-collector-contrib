// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sigv4authextension

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	sigv4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

type errorRoundTripper struct{}

func (*errorRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("error")
}

func TestRoundTrip(t *testing.T) {
	awsCredsProvider := mockCredentials()

	defaultRoundTripper := http.RoundTripper(http.DefaultTransport.(*http.Transport).Clone())
	errorRoundTripper := &errorRoundTripper{}

	tests := []struct {
		name        string
		rt          http.RoundTripper
		shouldError bool
		cfg         *Config
	}{
		{
			"valid_round_tripper",
			defaultRoundTripper,
			false,
			&Config{Region: "region", Service: "service", credsProvider: awsCredsProvider},
		},
		{
			"error_round_tripper",
			errorRoundTripper,
			true,
			&Config{Region: "region", Service: "service", AssumeRole: AssumeRole{ARN: "rolearn", STSRegion: "region"}, credsProvider: awsCredsProvider},
		},
		{
			"error_invalid_credsProvider",
			defaultRoundTripper,
			true,
			&Config{Region: "region", Service: "service", credsProvider: nil},
		},
	}

	awsSDKInfo := "awsSDKInfo"
	body := "body"

	for _, testcase := range tests {
		t.Run(testcase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, awsSDKInfo, r.Header.Get("User-Agent"))

				reqBody := r.Body
				content, err := io.ReadAll(reqBody)

				assert.NoError(t, err)
				assert.Equal(t, body, string(content))

				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			serverURL, _ := url.Parse(server.URL)

			sa := newSigv4Extension(testcase.cfg, awsSDKInfo, zap.NewNop())
			rt, err := sa.RoundTripper(testcase.rt)
			assert.NoError(t, err)

			newBody := strings.NewReader(body)
			req, err := http.NewRequest(http.MethodPost, serverURL.String(), newBody)
			assert.NoError(t, err)

			res, err := rt.RoundTrip(req)
			if testcase.shouldError {
				assert.Nil(t, res)
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, 200, res.StatusCode)
		})
	}
}

func TestInferServiceAndRegion(t *testing.T) {
	req1, err := http.NewRequest(http.MethodGet, "https://example.com", http.NoBody)
	assert.NoError(t, err)

	req2, err := http.NewRequest(http.MethodGet, "https://aps-workspaces.us-east-1.amazonaws.com/workspaces/ws-XXX/api/v1/remote_write", http.NoBody)
	assert.NoError(t, err)

	req3, err := http.NewRequest(http.MethodGet, "https://search-my-domain.us-east-1.es.amazonaws.com/_search?q=house", http.NoBody)
	assert.NoError(t, err)

	req4, err := http.NewRequest(http.MethodGet, "https://example.com", http.NoBody)
	assert.NoError(t, err)

	req5, err := http.NewRequest(http.MethodGet, "https://aps-workspaces.us-east-1.amazonaws.com/workspaces/ws-XXX/api/v1/remote_write", http.NoBody)
	assert.NoError(t, err)

	req6, err := http.NewRequest(http.MethodGet, "https://logs.us-east-1.amazonaws.com/v1/logs", http.NoBody)
	assert.NoError(t, err)

	req7, err := http.NewRequest(http.MethodGet, "https://xray.us-east-1.amazonaws.com/v1/traces", http.NoBody)
	assert.NoError(t, err)

	req8, err := http.NewRequest(http.MethodGet, "https://monitoring.us-east-1.amazonaws.com/v1/metrics", http.NoBody)
	assert.NoError(t, err)

	tests := []struct {
		name            string
		request         *http.Request
		cfg             *Config
		expectedService string
		expectedRegion  string
	}{
		{
			"no_service_or_region_match_with_no_config",
			req1,
			createDefaultConfig().(*Config),
			"",
			"",
		},
		{
			"amp_service_and_region_match_with_no_config",
			req2,
			createDefaultConfig().(*Config),
			"aps",
			"us-east-1",
		},
		{
			"es_service_and_region_match_with_no_config",
			req3,
			createDefaultConfig().(*Config),
			"es",
			"us-east-1",
		},
		{
			"no_match_with_config",
			req4,
			&Config{Region: "region", Service: "service", AssumeRole: AssumeRole{ARN: "rolearn", STSRegion: "region"}},
			"service",
			"region",
		},
		{
			"match_with_config",
			req5,
			&Config{Region: "region", Service: "service", AssumeRole: AssumeRole{ARN: "rolearn", STSRegion: "region"}},
			"service",
			"region",
		},
		{
			"logs_service_and_region_match_with_no_config",
			req6,
			createDefaultConfig().(*Config),
			"logs",
			"us-east-1",
		},
		{
			"xray_service_and_region_match_with_no_config",
			req7,
			createDefaultConfig().(*Config),
			"xray",
			"us-east-1",
		},
		{
			"monitoring_service_and_region_match_with_no_config",
			req8,
			createDefaultConfig().(*Config),
			"monitoring",
			"us-east-1",
		},
	}

	// run tests
	for _, testcase := range tests {
		t.Run(testcase.name, func(t *testing.T) {
			sa := newSigv4Extension(testcase.cfg, "awsSDKInfo", zap.NewNop())
			assert.NotNil(t, sa)

			rt, err := sa.RoundTripper(http.RoundTripper(http.DefaultTransport.(*http.Transport).Clone()))
			assert.NoError(t, err)
			si := rt.(*signingRoundTripper)

			service, region := si.inferServiceAndRegion(testcase.request)
			assert.Equal(t, testcase.expectedService, service)
			assert.Equal(t, testcase.expectedRegion, region)
		})
	}
}

func TestHashPayload(t *testing.T) {
	req1, err := http.NewRequest(http.MethodGet, "https://example.com", http.NoBody)
	assert.NoError(t, err)

	req2, err := http.NewRequest(http.MethodGet, "https://example.com", bytes.NewReader([]byte("This is a test.")))
	assert.NoError(t, err)

	req3, err := http.NewRequest(http.MethodGet, "https://example.com", http.NoBody)
	assert.NoError(t, err)
	req3.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("this will always fail") }

	tests := map[string]struct {
		request      *http.Request
		expectedHash string
		expectError  bool
	}{
		"empty_body": {
			request:      req1,
			expectedHash: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		},
		"simple_body": {
			request:      req2,
			expectedHash: "a8a2f6ebe286697c527eb35a58b5539532e9b3ae3b64d4eb0a46fb657b41562c",
		},
		"GetBody_error": {
			request:     req3,
			expectError: true,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			res, err := hashPayload(tc.request)
			assert.Equal(t, tc.expectedHash, res)
			if tc.expectError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestSignRequestSendsPayloadHash(t *testing.T) {
	var provider aws.CredentialsProvider = credentials.NewStaticCredentialsProvider("id", "secret", "")
	si := &signingRoundTripper{
		signer:        sigv4.NewSigner(),
		region:        "us-east-1",
		service:       "aoss",
		credsProvider: &provider,
		logger:        zap.NewNop(),
	}

	for name, body := range map[string]string{"body": `{"index":{}}`, "no body": ""} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, "https://example.aoss.amazonaws.com/_bulk", strings.NewReader(body))
			require.NoError(t, err)

			signed, err := si.signRequest(req)
			require.NoError(t, err)

			hash := sha256.Sum256([]byte(body))
			assert.Equal(t, hex.EncodeToString(hash[:]), signed.Header.Get("X-Amz-Content-Sha256"))
			assert.Contains(t, signed.Header.Get("Authorization"), "x-amz-content-sha256")
			assert.Empty(t, req.Header.Get("X-Amz-Content-Sha256"))
		})
	}
}
