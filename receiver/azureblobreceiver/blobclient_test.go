// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

func TestReadBlobStreamsResponse(t *testing.T) {
	const contents = "blob contents"
	payload := strings.NewReader(contents)
	body := &trackedReadCloser{Reader: payload}
	service, err := azblob.NewClientWithNoCredential(storageAccountURL, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: blobTransport(func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, "/logs/blob.gz", req.URL.Path)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Length": {"13"}, "Etag": {`"version"`}},
				Body:       body,
				Request:    req,
			}, nil
		})},
	})
	require.NoError(t, err)
	client := &azureBlobClient{serviceClient: service}

	reader, err := client.readBlob(t.Context(), "logs", "blob.gz")
	require.NoError(t, err)
	assert.Equal(t, len(contents), payload.Len())
	assert.Zero(t, body.closes)
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, contents, string(data))
	require.NoError(t, reader.Close())
	assert.Equal(t, 1, body.closes)
}

type blobTransport func(*http.Request) (*http.Response, error)

func TestDeleteBlobVersion(t *testing.T) {
	service, err := azblob.NewClientWithNoCredential(storageAccountURL, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: blobTransport(func(req *http.Request) (*http.Response, error) {
			assert.Equal(t, http.MethodDelete, req.Method)
			assert.Equal(t, "/logs/blob.gz", req.URL.Path)
			assert.Equal(t, `"downloaded-version"`, req.Header.Get("If-Match"))
			return &http.Response{StatusCode: http.StatusAccepted, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
		})},
	})
	require.NoError(t, err)
	client := &azureBlobClient{serviceClient: service}
	require.NoError(t, client.deleteBlobVersion(t.Context(), "logs", "blob.gz", `"downloaded-version"`))
}

func (f blobTransport) Do(req *http.Request) (*http.Response, error) { return f(req) }

const (
	goodConnectionString = "DefaultEndpointsProtocol=https;AccountName=accountName;AccountKey=+idLkHYcL0MUWIKYHm2j4Q==;EndpointSuffix=core.windows.net"
	badConnectionString  = "DefaultEndpointsProtocol=https;AccountName=accountName;AccountKey=accountkey;EndpointSuffix=core.windows.net"

	storageAccountURL = "https://accountName.blob.core.windows.net"
)

func TestNewBlobClientFromConnectionString(t *testing.T) {
	blobClient, err := newBlobClientFromConnectionString(goodConnectionString, zaptest.NewLogger(t))

	require.NoError(t, err)
	require.NotNil(t, blobClient)
	assert.NotNil(t, blobClient.serviceClient)
}

func TestNewBlobClientFromConnectionStringError(t *testing.T) {
	blobClient, err := newBlobClientFromConnectionString(badConnectionString, zaptest.NewLogger(t))

	assert.Error(t, err)
	assert.Nil(t, blobClient)
}

func TestNewBlobClientFromCredentials(t *testing.T) {
	var cred azcore.TokenCredential = (*azidentity.ClientSecretCredential)(nil)
	blobClient, err := newBlobClientFromCredential(storageAccountURL, cred, zaptest.NewLogger(t))

	require.NoError(t, err)
	require.NotNil(t, blobClient)
	assert.NotNil(t, blobClient.serviceClient)
}

func TestBlobRequestErrors(t *testing.T) {
	const query = "sig=synthetic"
	cause := &url.Error{Op: "Get", URL: "https://example.com/logs/blob?" + query, Err: io.ErrUnexpectedEOF}
	wrapped := fmt.Errorf("request failed: %w", cause)
	service, err := azblob.NewClientWithNoCredential(storageAccountURL, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Retry: policy.RetryOptions{MaxRetries: -1}, Transport: blobTransport(func(*http.Request) (*http.Response, error) {
			return nil, wrapped
		})},
	})
	require.NoError(t, err)
	client := &azureBlobClient{serviceClient: service}
	ctx := t.Context()
	etag := azcore.ETag("version")
	download := &blobDownload{ReadCloser: io.NopCloser(iotest.ErrReader(wrapped)), etag: &etag}
	_, listErr := client.listBlobs(ctx, "logs")
	_, readErr := client.readBlob(ctx, "logs", "blob")
	_, retryErr := download.Read(make([]byte, 1))
	for op, requestErr := range map[string]error{
		"list":     listErr,
		"download": readErr,
		"retry":    retryErr,
		"metadata": client.markDecodeFailed(ctx, "logs", "blob", download),
		"delete":   client.deleteBlob(ctx, "logs", "blob"),
	} {
		t.Run(op, func(t *testing.T) {
			require.ErrorIs(t, requestErr, io.ErrUnexpectedEOF)
			var original *url.Error
			require.ErrorAs(t, requestErr, &original)
			assert.Same(t, cause, original)
			assert.Contains(t, requestErr.Error(), "request failed: Get \"https://example.com/logs/blob\"")
			assert.NotContains(t, requestErr.Error(), query)
		})
	}
	assert.Contains(t, cause.URL, query)
}

func TestSanitizeBlobErrorUnchanged(t *testing.T) {
	require.NoError(t, sanitizeBlobError(nil))
	assert.Same(t, io.EOF, sanitizeBlobError(io.EOF))
	err := &url.Error{Op: "Get", URL: "https://example.com/logs/blob", Err: io.ErrUnexpectedEOF}
	assert.Same(t, err, sanitizeBlobError(err))
}
