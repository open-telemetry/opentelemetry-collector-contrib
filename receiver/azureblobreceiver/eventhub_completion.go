// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

// Receipts survive partition handoff and checkpoint failures. They are written
// after pipeline acceptance and before deletion, and retained for duplicate
// notifications that can arrive after the partition checkpoint has advanced.
type blobCompletionStore interface {
	load(context.Context, string) (azcore.ETag, error)
	save(context.Context, string, azcore.ETag) error
}

type azureBlobCompletionStore struct {
	container *container.Client
	prefix    string
}

type blobCompletion struct {
	ETag azcore.ETag `json:"etag"`
}

func (s *azureBlobCompletionStore) load(ctx context.Context, key string) (azcore.ETag, error) {
	response, err := s.container.NewBlobClient(s.prefix+key).DownloadStream(ctx, nil)
	if bloberror.HasCode(err, bloberror.BlobNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	var receipt blobCompletion
	if err := json.NewDecoder(response.Body).Decode(&receipt); err != nil {
		return "", err
	}
	if receipt.ETag == "" {
		return "", errors.New("blob completion receipt is missing its ETag")
	}
	return receipt.ETag, nil
}

func (s *azureBlobCompletionStore) save(ctx context.Context, key string, etag azcore.ETag) error {
	payload, err := json.Marshal(blobCompletion{ETag: etag})
	if err != nil {
		return err
	}
	_, err = s.container.NewBlockBlobClient(s.prefix+key).Upload(ctx, streaming.NopCloser(bytes.NewReader(payload)), nil)
	return err
}
