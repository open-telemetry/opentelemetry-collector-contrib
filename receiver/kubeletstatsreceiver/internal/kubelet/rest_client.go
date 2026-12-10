// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/kubeletstatsreceiver/internal/kubelet"

import (
	"context"

	kube "github.com/open-telemetry/opentelemetry-collector-contrib/internal/kubelet"
)

// RestClient is swappable for testing.
type RestClient interface {
	StatsSummary(ctx context.Context) ([]byte, error)
	Pods(ctx context.Context) ([]byte, error)
}

// HTTPRestClient is a thin wrapper around a kubelet client, encapsulating endpoints
// and their corresponding http methods. The endpoints /stats/container /spec/
// are excluded because they require cadvisor. The /metrics endpoint is excluded
// because it returns Prometheus data.
type HTTPRestClient struct {
	client kube.Client
}

func NewRestClient(client kube.Client) *HTTPRestClient {
	return &HTTPRestClient{client: client}
}

func (c *HTTPRestClient) StatsSummary(ctx context.Context) ([]byte, error) {
	return c.get(ctx, "/stats/summary")
}

func (c *HTTPRestClient) Pods(ctx context.Context) ([]byte, error) {
	return c.get(ctx, "/pods")
}

// get uses the context-aware client method when available, so the request
// is canceled with the scrape and its telemetry is parented to the scrape.
func (c *HTTPRestClient) get(ctx context.Context, path string) ([]byte, error) {
	if cc, ok := c.client.(kube.ContextClient); ok {
		return cc.GetWithContext(ctx, path)
	}
	return c.client.Get(path)
}
