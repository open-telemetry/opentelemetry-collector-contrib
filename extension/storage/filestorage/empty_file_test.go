// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package filestorage

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension/xextension/storage"
)

func TestEmptyFileRemovedOnClose(t *testing.T) {
	ctx := t.Context()
	lfs := newTestExtension(t).(*localFileStorage)
	path := func(name string) string { return filepath.Join(lfs.cfg.Directory, "receiver_nop_"+name) }

	// A file whose keys were all deleted is removed when its client is closed.
	emptied, err := lfs.GetClient(ctx, component.KindReceiver, newTestEntity("emptied"), "")
	require.NoError(t, err)
	require.NoError(t, emptied.Set(ctx, "key", []byte("value")))
	require.NoError(t, emptied.(storage.Walker).Walk(ctx, func(key string, _ []byte) ([]*storage.Operation, error) {
		return []*storage.Operation{storage.DeleteOperation(key)}, nil
	}))
	require.FileExists(t, path("emptied"))
	require.NoError(t, emptied.Close(ctx))
	assert.NoFileExists(t, path("emptied"))

	// A file with data stays.
	withData, err := lfs.GetClient(ctx, component.KindReceiver, newTestEntity("with_data"), "")
	require.NoError(t, err)
	require.NoError(t, withData.Set(ctx, "key", []byte("value")))
	require.NoError(t, withData.Close(ctx))
	assert.FileExists(t, path("with_data"))

	// A file that is reserved by another GetClient call is not removed.
	release := lfs.reserve(path("reserved"))
	reserved, err := lfs.GetClient(ctx, component.KindReceiver, newTestEntity("reserved"), "")
	require.NoError(t, err)
	require.NoError(t, reserved.Close(ctx))
	assert.FileExists(t, path("reserved"))
	release()
}
