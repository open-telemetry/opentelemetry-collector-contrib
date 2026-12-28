// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oraclecloud

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMockProvider_Metadata(t *testing.T) {
	p := MockProvider{}
	p.On("Metadata").Return(&ComputeMetadata{HostDisplayName: "foo"}, nil)
	metadata, err := p.Metadata(t.Context())
	require.NoError(t, err)
	require.NotNil(t, metadata)
	assert.Equal(t, "foo", metadata.HostDisplayName)
}

func TestMockProvider_MetadataWrongType(t *testing.T) {
	p := MockProvider{}
	p.On("Metadata").Return("not metadata", nil)
	assert.PanicsWithValue(t, "MockProvider: expected *ComputeMetadata, got string", func() {
		_, _ = p.Metadata(t.Context())
	})
}

func TestMockProvider_MetadataNil(t *testing.T) {
	p := MockProvider{}
	p.On("Metadata").Return(nil, assert.AnError)
	metadata, err := p.Metadata(t.Context())
	require.ErrorIs(t, err, assert.AnError)
	assert.Nil(t, metadata)
}
