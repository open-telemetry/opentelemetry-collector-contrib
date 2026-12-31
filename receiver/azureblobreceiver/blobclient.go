// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/url"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"go.uber.org/zap"
)

type blobClient interface {
	readBlob(ctx context.Context, containerName, blobName string) (*blobDownload, error)
	listBlobs(ctx context.Context, containerName string) ([]string, error)
	deleteBlob(ctx context.Context, containerName, blobName string) error
	deleteBlobVersion(ctx context.Context, containerName, blobName string, etag azcore.ETag) error
	markDecodeFailed(ctx context.Context, containerName, blobName string, download *blobDownload) error
}

const decodeFailedMetadataKey = "otel_decode_failed"

type blobDownload struct {
	io.ReadCloser
	etag     *azcore.ETag
	metadata map[string]*string
}

type azureBlobClient struct {
	serviceClient *azblob.Client
	logger        *zap.Logger
}

var _ blobClient = (*azureBlobClient)(nil)

func (bc *azureBlobClient) listBlobs(ctx context.Context, containerName string) ([]string, error) {
	var blobs []string
	pager := bc.serviceClient.NewListBlobsFlatPager(containerName, &azblob.ListBlobsFlatOptions{
		Include: azblob.ListBlobsInclude{Metadata: true},
	})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, sanitizeBlobError(err)
		}
		for _, blob := range page.Segment.BlobItems {
			if blob.Name != nil && !decodeFailed(blob.Metadata) {
				blobs = append(blobs, *blob.Name)
			}
		}
	}
	return blobs, nil
}

func (bc *azureBlobClient) readBlob(ctx context.Context, containerName, blobName string) (*blobDownload, error) {
	get, err := bc.serviceClient.DownloadStream(ctx, containerName, blobName, nil)
	if err != nil {
		return nil, sanitizeBlobError(err)
	}

	return &blobDownload{
		ReadCloser: get.NewRetryReader(ctx, &azblob.RetryReaderOptions{}),
		etag:       get.ETag,
		metadata:   get.Metadata,
	}, nil
}

func decodeFailed(metadata map[string]*string) bool {
	for key, value := range metadata {
		if strings.EqualFold(key, decodeFailedMetadataKey) && value != nil && strings.EqualFold(*value, "true") {
			return true
		}
	}
	return false
}

func (bc *azureBlobClient) markDecodeFailed(ctx context.Context, containerName, blobName string, download *blobDownload) error {
	if download.etag == nil || *download.etag == "" {
		return errors.New("cannot mark decode failure without the downloaded blob's ETag")
	}
	metadata := maps.Clone(download.metadata)
	if metadata == nil {
		metadata = make(map[string]*string)
	}
	for key := range metadata {
		if strings.EqualFold(key, decodeFailedMetadataKey) {
			delete(metadata, key)
		}
	}
	failed := "true"
	metadata[decodeFailedMetadataKey] = &failed
	client := bc.serviceClient.ServiceClient().NewContainerClient(containerName).NewBlobClient(blobName)
	_, err := client.SetMetadata(ctx, metadata, &blob.SetMetadataOptions{
		AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: download.etag},
		},
	})
	return sanitizeBlobError(err)
}

func (bc *azureBlobClient) deleteBlob(ctx context.Context, containerName, blobName string) error {
	_, err := bc.serviceClient.DeleteBlob(ctx, containerName, blobName, nil)
	return sanitizeBlobError(err)
}

func (bc *azureBlobClient) deleteBlobVersion(ctx context.Context, containerName, blobName string, etag azcore.ETag) error {
	_, err := bc.serviceClient.DeleteBlob(ctx, containerName, blobName, &azblob.DeleteBlobOptions{
		AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: &etag},
		},
	})
	return err
}

func newBlobClientFromConnectionString(connectionString string, logger *zap.Logger) (*azureBlobClient, error) {
	serviceClient, err := azblob.NewClientFromConnectionString(connectionString, nil)
	if err != nil {
		return nil, sanitizeBlobError(err)
	}

	return &azureBlobClient{
		serviceClient,
		logger,
	}, nil
}

func newBlobClientFromCredential(storageAccountURL string, cred azcore.TokenCredential, logger *zap.Logger) (*azureBlobClient, error) {
	serviceClient, err := azblob.NewClient(storageAccountURL, cred, nil)
	if err != nil {
		return nil, sanitizeBlobError(err)
	}

	return &azureBlobClient{
		serviceClient,
		logger,
	}, nil
}

func (d *blobDownload) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	return n, sanitizeBlobError(err)
}

type blobRequestError struct {
	message string
	cause   error
}

func (e *blobRequestError) Error() string { return e.message }
func (e *blobRequestError) Unwrap() error { return e.cause }

func sanitizeBlobError(err error) error {
	if err == nil {
		return nil
	}
	var requestErr *url.Error
	if !errors.As(err, &requestErr) {
		return err
	}
	endpoint, _, found := strings.Cut(requestErr.URL, "?")
	if !found {
		return err
	}

	// Preserve SDK error identity for callers while omitting query parameters from diagnostics.
	cleaned := *requestErr
	cleaned.URL = endpoint
	return &blobRequestError{
		message: strings.ReplaceAll(err.Error(), requestErr.Error(), cleaned.Error()),
		cause:   err,
	}
}
