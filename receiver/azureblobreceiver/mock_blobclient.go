// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	bytes "bytes"
	context "context"
	"io"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	mock "github.com/stretchr/testify/mock"
)

type mockBlobClient struct {
	mock.Mock
}

func (_m *mockBlobClient) deleteBlobVersion(ctx context.Context, containerName, blobName string, etag azcore.ETag) error {
	return _m.Called(ctx, containerName, blobName, etag).Error(0)
}

// ReadBlob provides a mock function with given fields: ctx, containerName, blobName
func (_m *mockBlobClient) readBlob(ctx context.Context, containerName, blobName string) (*blobDownload, error) {
	ret := _m.Called(ctx, containerName, blobName)

	var r0 *blobDownload
	if rf, ok := ret.Get(0).(func(context.Context, string, string) *blobDownload); ok {
		r0 = rf(ctx, containerName, blobName)
	} else if ret.Get(0) != nil {
		r0 = ret.Get(0).(*blobDownload)
	}

	var r1 error
	if rf, ok := ret.Get(1).(func(context.Context, string, string) error); ok {
		r1 = rf(ctx, containerName, blobName)
	} else {
		r1 = ret.Error(1)
	}

	return r0, r1
}

func (_m *mockBlobClient) markDecodeFailed(ctx context.Context, containerName, blobName string, download *blobDownload) error {
	return _m.Called(ctx, containerName, blobName, download).Error(0)
}

func (_m *mockBlobClient) listBlobs(ctx context.Context, containerName string) ([]string, error) {
	ret := _m.Called(ctx, containerName)

	var r0 []string
	if rf, ok := ret.Get(0).(func(context.Context, string) []string); ok {
		r0 = rf(ctx, containerName)
	} else if ret.Get(0) != nil {
		r0 = ret.Get(0).([]string)
	}

	var r1 error
	if rf, ok := ret.Get(1).(func(context.Context, string) error); ok {
		r1 = rf(ctx, containerName)
	} else {
		r1 = ret.Error(1)
	}

	return r0, r1
}

// DeleteBlob provides a mock function with given fields: ctx, containerName, blobName
func (_m *mockBlobClient) deleteBlob(ctx context.Context, containerName, blobName string) error {
	ret := _m.Called(ctx, containerName, blobName)

	var r0 error
	if rf, ok := ret.Get(0).(func(context.Context, string, string) error); ok {
		r0 = rf(ctx, containerName, blobName)
	} else {
		r0 = ret.Error(0)
	}

	return r0
}

func newMockBlobClient() *mockBlobClient {
	blobClient := &mockBlobClient{}
	blobClient.On("readBlob", mock.Anything, mock.Anything, mock.Anything).Return(func(context.Context, string, string) *blobDownload {
		return &blobDownload{ReadCloser: io.NopCloser(&bytes.Buffer{})}
	}, nil)
	blobClient.On("listBlobs", mock.Anything, mock.Anything).Return([]string{}, nil)
	blobClient.On("deleteBlob", mock.Anything, mock.Anything, mock.Anything).Return(nil)
	return blobClient
}
