// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xstreamencoding"
)

func TestPollingQuarantinesPartialJSON(t *testing.T) {
	storage := &pollingBlobStorage{data: []byte("{\"body\":\"valid\"}\n{invalid")}
	sink := &consumertest.LogsSink{}
	for range 3 {
		r := newTextReceiver(t, "polling", CompressionNone, storage.client(t), sink)
		r.logsDecoder = logsDecoderFactoryFunc(func(reader io.Reader, _ ...encoding.DecoderOption) (encoding.LogsDecoder, error) {
			decoder := json.NewDecoder(reader)
			return xstreamencoding.NewLogsDecoderAdapter(func() (plog.Logs, error) {
				var record map[string]any
				if err := decoder.Decode(&record); err != nil {
					return plog.Logs{}, err
				}
				logs := plog.NewLogs()
				body := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().Body()
				require.NoError(t, body.SetEmptyMap().FromRaw(record))
				return logs, nil
			}, decoder.InputOffset), nil
		})
		r.blobEventHandler.(*blobEventHandler).processContainers(t.Context())
	}
	assert.Equal(t, 1, sink.LogRecordCount())
	assert.Equal(t, 1, storage.downloads)
	assert.Equal(t, 1, storage.marks)
	assert.True(t, storage.marked)
	assert.False(t, storage.deleted)
}

func TestPollingQuarantinesCorruptBlobAcrossRestarts(t *testing.T) {
	for _, markFailures := range []int{0, 1} {
		t.Run(fmt.Sprintf("metadata failures=%d", markFailures), func(t *testing.T) {
			valid := gzipBytes(t, []byte(strings.Repeat("record\n", 2501)))
			storage := &pollingBlobStorage{data: bytes.Clone(valid), markFailures: markFailures}
			storage.data[len(storage.data)-8] ^= 0xff
			sink := &consumertest.LogsSink{}
			poll := func() {
				r := newTextReceiver(t, "polling", CompressionGzip, storage.client(t), sink)
				r.blobEventHandler.(*blobEventHandler).processContainers(t.Context())
			}

			// Each poll uses a new client and receiver, so only persisted metadata can prevent replay.
			for range markFailures + 3 {
				poll()
			}
			assert.Equal(t, markFailures+1, storage.downloads)
			assert.Equal(t, markFailures+1, storage.marks)
			assert.Equal(t, 2000*(markFailures+1), sink.LogRecordCount())
			assert.True(t, storage.marked)
			assert.False(t, storage.deleted)

			storage.data = valid
			storage.marked = false
			storage.version++
			poll()
			assert.True(t, storage.deleted)
			assert.Equal(t, 2000*(markFailures+1)+2501, sink.LogRecordCount())
		})
	}
}

func TestPollingRetriesConsumerFailures(t *testing.T) {
	storage := &pollingBlobStorage{data: gzipBytes(t, []byte(strings.Repeat("record\n", 2501)))}
	calls, accepted := 0, 0
	next, err := consumer.NewLogs(func(_ context.Context, logs plog.Logs) error {
		calls++
		if calls == 2 {
			return consumererror.NewPermanent(errors.New("consumer rejected batch"))
		}
		accepted += logs.LogRecordCount()
		return nil
	})
	require.NoError(t, err)
	for range 2 {
		r := newTextReceiver(t, "polling", CompressionGzip, storage.client(t), next)
		r.blobEventHandler.(*blobEventHandler).processContainers(t.Context())
	}
	assert.Equal(t, 2, storage.downloads)
	assert.Zero(t, storage.marks)
	assert.False(t, storage.marked)
	assert.True(t, storage.deleted)
	assert.Equal(t, 3501, accepted)
}

func TestMarkDecodeFailedDoesNotModifyChangedBlob(t *testing.T) {
	storage := &pollingBlobStorage{data: []byte("invalid")}
	client := storage.client(t)
	download, err := client.readBlob(t.Context(), "logs", "logs-1")
	require.NoError(t, err)
	require.NoError(t, download.Close())
	storage.version++
	storage.data = []byte("repaired")
	err = client.markDecodeFailed(t.Context(), "logs", "logs-1", download)
	require.Error(t, err)
	assert.True(t, bloberror.HasCode(err, bloberror.ConditionNotMet))
	assert.False(t, storage.marked)
	assert.Equal(t, "repaired", string(storage.data))
}

func TestMarkDecodeFailedRequiresETag(t *testing.T) {
	storage := &pollingBlobStorage{}
	err := storage.client(t).markDecodeFailed(t.Context(), "logs", "logs-1", &blobDownload{})
	require.ErrorContains(t, err, "ETag")
	assert.Zero(t, storage.marks)
}

type pollingBlobStorage struct {
	data         []byte
	version      int
	marked       bool
	deleted      bool
	downloads    int
	marks        int
	markFailures int
}

func (s *pollingBlobStorage) client(t *testing.T) *azureBlobClient {
	t.Helper()
	service, err := azblob.NewClientWithNoCredential(storageAccountURL, &azblob.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: blobTransport(func(req *http.Request) (*http.Response, error) {
			headers := make(http.Header)
			for name, values := range req.Header {
				for _, value := range values {
					headers.Add(name, value)
				}
			}
			resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req}
			etag := fmt.Sprintf(`"v%d"`, s.version)
			switch {
			case req.Method == http.MethodGet && req.URL.Query().Get("comp") == "list":
				assert.Contains(t, req.URL.Query().Get("include"), "metadata")
				items := ""
				if !s.deleted {
					items = fmt.Sprintf(`<Blob><Name>logs-1</Name><Metadata><Owner>existing</Owner><OTEL_DECODE_FAILED>%t</OTEL_DECODE_FAILED></Metadata></Blob>`, s.marked)
				}
				resp.Header.Set("Content-Type", "application/xml")
				resp.Body = io.NopCloser(strings.NewReader("<EnumerationResults><Blobs>" + items + "</Blobs><NextMarker/></EnumerationResults>"))
			case req.Method == http.MethodGet:
				s.downloads++
				resp.Header.Set("Content-Length", fmt.Sprint(len(s.data)))
				resp.Header.Set("ETag", etag)
				resp.Header.Set("X-Ms-Meta-Owner", "existing")
				resp.Header.Set("X-Ms-Meta-OTEL_DECODE_FAILED", fmt.Sprint(s.marked))
				resp.Body = io.NopCloser(bytes.NewReader(s.data))
			case req.Method == http.MethodPut && req.URL.Query().Get("comp") == "metadata":
				s.marks++
				assert.Equal(t, "existing", headers.Get("X-Ms-Meta-Owner"))
				assert.Equal(t, []string{"true"}, headers.Values("X-Ms-Meta-OTEL_DECODE_FAILED"))
				switch {
				case headers.Get("If-Match") != etag:
					resp.StatusCode = http.StatusPreconditionFailed
					resp.Header.Set("X-Ms-Error-Code", "ConditionNotMet")
				case s.markFailures > 0:
					s.markFailures--
					resp.StatusCode = http.StatusForbidden
					resp.Header.Set("X-Ms-Error-Code", "AuthorizationFailure")
				default:
					s.marked = true
					s.version++
				}
				resp.Body = http.NoBody
			case req.Method == http.MethodDelete:
				s.deleted = true
				resp.StatusCode = http.StatusAccepted
				resp.Body = http.NoBody
			default:
				t.Errorf("unexpected request: %s %s", req.Method, req.URL)
				resp.StatusCode = http.StatusBadRequest
				resp.Body = http.NoBody
			}
			return resp, nil
		})},
	})
	require.NoError(t, err)
	return &azureBlobClient{serviceClient: service}
}
