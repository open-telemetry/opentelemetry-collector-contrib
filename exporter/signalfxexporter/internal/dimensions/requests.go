// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dimensions // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/signalfxexporter/internal/dimensions"

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
)

// ReqSender is a direct port of
// https://github.com/signalfx/signalfx-agent/blob/main/pkg/core/writer/requests/sender.go.
type ReqSender struct {
	client               *http.Client
	requests             chan *http.Request
	workerCount          uint
	additionalDimensions map[string]string
	runningWorkers       *atomic.Int64
}

func NewReqSender(client *http.Client,
	workerCount uint, diagnosticDimensions map[string]string,
) *ReqSender {
	return &ReqSender{
		client:               client,
		additionalDimensions: diagnosticDimensions,
		// Unbuffered so that it blocks clients
		requests:       make(chan *http.Request),
		workerCount:    workerCount,
		runningWorkers: &atomic.Int64{},
	}
}

// Send sends the request. Not thread-safe.
func (rs *ReqSender) Send(ctx context.Context, req *http.Request) {
	// Slight optimization to avoid spinning up unnecessary workers if there
	// aren't ever that many dim updates. Once workers start, they remain for the
	// duration of the agent.
	select {
	case <-ctx.Done():
		return
	case rs.requests <- req:
		return
	default:
		if rs.runningWorkers.Load() < int64(rs.workerCount) {
			go rs.processRequests(ctx)
		}

		// Block until we can get through a request, unless context has been cancelled.
		select {
		case <-ctx.Done():
			return
		case rs.requests <- req:
		}
	}
}

func (rs *ReqSender) processRequests(ctx context.Context) {
	rs.runningWorkers.Add(1)
	defer rs.runningWorkers.Add(-1)

	for {
		select {
		case <-ctx.Done():
			return
		case req := <-rs.requests:
			if err := rs.sendRequest(req); err != nil {
				continue
			}
		}
	}
}

func (rs *ReqSender) sendRequest(req *http.Request) error {
	body, statusCode, err := sendRequest(rs.client, req)
	// If it was successful there is nothing else to do.
	if statusCode == 200 {
		onRequestSuccess(req, body)
		return nil
	}

	if err != nil {
		err = fmt.Errorf("error making HTTP request to %s: %w", req.URL.String(), err)
	} else {
		err = fmt.Errorf("unexpected status code %d on response for request to %s: %s", statusCode, req.URL.String(), string(body))
	}

	onRequestFailed(req, statusCode, err)

	return err
}

type key int

const (
	RequestFailedCallbackKey  key = 1
	RequestSuccessCallbackKey key = 2
)

type (
	RequestFailedCallback  func(statusCode int, err error)
	RequestSuccessCallback func([]byte)
)

func onRequestSuccess(req *http.Request, body []byte) {
	ctx := req.Context()
	cb, ok := ctx.Value(RequestSuccessCallbackKey).(RequestSuccessCallback)
	if !ok {
		return
	}
	cb(body)
}

func onRequestFailed(req *http.Request, statusCode int, err error) {
	ctx := req.Context()
	cb, ok := ctx.Value(RequestFailedCallbackKey).(RequestFailedCallback)
	if !ok {
		return
	}
	cb(statusCode, err)
}

// maxResponseBodySize bounds the reply, which is only used in error messages.
const maxResponseBodySize = 64 * 1024

func sendRequest(client *http.Client, req *http.Request) ([]byte, int, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	body, err := boundedio.ReadAll(resp.Body, maxResponseBodySize)
	return body, resp.StatusCode, err
}
