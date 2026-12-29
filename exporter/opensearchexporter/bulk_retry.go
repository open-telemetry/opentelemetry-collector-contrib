// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"github.com/opensearch-project/opensearch-go/v4/opensearchutil"
	"go.opentelemetry.io/collector/consumer/consumererror"
)

// opensearch-go v4.6 retries EOF even with DisableRetry set, but doesn't
// rewind the body in that case. Report a missing response as an unexpected
// EOF so exporterhelper can retry with a fresh request body.
type bulkTransport struct {
	http.RoundTripper
}

func (t bulkTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if !strings.HasSuffix(req.URL.Path, "/_bulk") {
		return resp, err
	}
	if errors.Is(err, io.EOF) {
		return resp, io.ErrUnexpectedEOF
	}
	if err == nil && resp != nil && resp.Body != nil && resp.Body != http.NoBody {
		resp.Body = &bulkResponseBody{ReadCloser: resp.Body, status: resp.StatusCode}
	}
	return resp, err
}

// opensearch-go v4.6 reads and closes the body in Perform, but on a read
// failure leaves the closed body for Do or ParseError to read again.
// Return the original failure on that second read without buffering the body.
type bulkResponseBody struct {
	io.ReadCloser
	status int
	err    error
}

func (b *bulkResponseBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.err = &bulkReadError{status: b.status, cause: err}
		return n, b.err
	}
	return n, err
}

type bulkReadError struct {
	status int
	cause  error
}

func (e *bulkReadError) Error() string {
	return fmt.Sprintf("HTTP %d: %v", e.status, e.cause)
}

func (e *bulkReadError) Unwrap() error {
	return e.cause
}

// One bulkRequest spans all flushes of a single export. Workers can report
// errors while the producer is still encoding items, or after Close returns
// early on cancellation.
type bulkRequest struct {
	bulkIndexer opensearchutil.BulkIndexer

	mu         sync.Mutex
	errs       []error
	requestErr error
}

func (b *bulkRequest) add(ctx context.Context, item opensearchutil.BulkIndexerItem) {
	if err := b.bulkIndexer.Add(ctx, item); err != nil {
		b.retryRequest(err)
	}
}

func (b *bulkRequest) close(ctx context.Context) {
	if err := b.bulkIndexer.Close(ctx); err != nil {
		b.retryRequest(err)
	}
}

func (b *bulkRequest) onIndexerError(_ context.Context, err error) {
	if err != nil {
		b.recordFailure(opensearchapi.BulkRespItem{}, err)
	}
}

// A transport failure has no item status. A document rejection always
// belongs to that item, even if another flush failed in the same request.
func (b *bulkRequest) recordFailure(resp opensearchapi.BulkRespItem, err error) {
	if resp.Status == 0 && isRetryableError(err) {
		b.retryRequest(err)
		return
	}
	if err == nil {
		err = responseAsError(resp)
	}
	b.appendError(consumererror.NewPermanent(err))
}

func (b *bulkRequest) appendError(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.errs = append(b.errs, err)
}

func (b *bulkRequest) retryRequest(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.errs = append(b.errs, err)
	if b.requestErr == nil {
		b.requestErr = err
	}
}

func (b *bulkRequest) joinedError() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	// A failed flush is reported once per item and again by the indexer.
	// Return one bare error so exporterhelper retries the entire request.
	// Joining an item error could narrow the retry or suppress it entirely.
	if b.requestErr != nil {
		return b.requestErr
	}
	return errors.Join(b.errs...)
}

// isRetryableError identifies transport failures shared by all three signals.
// net.Error includes DNS and connection errors, even for misconfigured hosts.
// Let exporterhelper apply the configured backoff and handle cancellation
// during shutdown. Local encoding errors remain permanent.
func isRetryableError(err error) bool {
	if err == nil {
		return false
	}
	// A failed read of an HTTP rejection must not turn it into a retry.
	if readErr, ok := errors.AsType[*bulkReadError](err); ok {
		return readErr.status >= http.StatusOK && readErr.status < http.StatusMultipleChoices
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	_, ok := errors.AsType[net.Error](err)
	return ok
}
