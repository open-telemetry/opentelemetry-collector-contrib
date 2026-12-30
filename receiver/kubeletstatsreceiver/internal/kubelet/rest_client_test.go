// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kubelet

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	kube "github.com/open-telemetry/opentelemetry-collector-contrib/internal/kubelet"
)

func TestRestClient(t *testing.T) {
	rest := NewRestClient(&fakeClient{})
	resp, _ := rest.StatsSummary(t.Context())
	require.Equal(t, "/stats/summary", string(resp))
	resp, _ = rest.Pods(t.Context())
	require.Equal(t, "/pods", string(resp))
}

var _ kube.Client = (*fakeClient)(nil)

type fakeClient struct{}

func (*fakeClient) Get(path string) ([]byte, error) {
	return []byte(path), nil
}

func TestRestClientPassesContext(t *testing.T) {
	type ctxKey struct{}
	fc := &fakeContextClient{}
	rest := NewRestClient(fc)
	ctx := context.WithValue(t.Context(), ctxKey{}, "scrape")

	resp, err := rest.StatsSummary(ctx)
	require.NoError(t, err)
	require.Equal(t, "/stats/summary", string(resp))
	require.Equal(t, "scrape", fc.ctx.Value(ctxKey{}))

	resp, err = rest.Pods(ctx)
	require.NoError(t, err)
	require.Equal(t, "/pods", string(resp))
	require.Equal(t, "scrape", fc.ctx.Value(ctxKey{}))
}

var _ kube.ContextClient = (*fakeContextClient)(nil)

type fakeContextClient struct {
	fakeClient
	ctx context.Context
}

func (f *fakeContextClient) GetWithContext(ctx context.Context, path string) ([]byte, error) {
	f.ctx = ctx
	return []byte(path), nil
}
