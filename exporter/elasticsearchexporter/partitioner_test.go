// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter"

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/client"
)

func TestGetKey(t *testing.T) {
	for _, tc := range []struct {
		name         string
		metadataKeys []string
		metadata     map[string][]string
		expected     string
	}{
		{
			name:         "empty",
			metadataKeys: nil,
			metadata: map[string][]string{
				"key1": {"val1"},
			},
			expected: "",
		},
		{
			name:         "with_missing_key",
			metadataKeys: []string{"key404"},
			metadata: map[string][]string{
				"key1": {"val1"},
			},
			expected: "",
		},
		{
			name:         "with_key_in_metadata",
			metadataKeys: []string{"key1"},
			metadata: map[string][]string{
				"key1": {"val1"},
			},
			expected: "key1\x00val1",
		},
		{
			name:         "with_multiple_key_in_metadata",
			metadataKeys: []string{"key1", "key2"},
			metadata: map[string][]string{
				"key1": {"val1"},
				"key2": {"val2.1", "val2.2", "val2.3"},
			},
			expected: "key1\x00val1\x00key2\x00val2.1\x00val2.2\x00val2.3",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := client.NewContext(t.Context(), client.Info{
				Metadata: client.NewMetadata(tc.metadata),
			})
			assert.Equal(t, tc.expected, metadataKeysPartitioner{keys: tc.metadataKeys}.GetKey(ctx, nil))
		})
	}
}

func TestMergeCtx(t *testing.T) {
	for _, tc := range []struct {
		name         string
		metadataKeys []string
		metadata1    map[string][]string
		metadata2    map[string][]string
		expected     map[string][]string
		expectPanic  string
	}{
		{
			name:         "no_partition_keys",
			metadataKeys: nil,
			metadata1:    map[string][]string{"key1": {"val1"}},
			metadata2:    map[string][]string{"key1": {"val1"}},
			expected:     map[string][]string{},
		},
		{
			name:         "equal_values",
			metadataKeys: []string{"key1", "key2"},
			metadata1: map[string][]string{
				"key1": {"val1"},
				"key2": {"val2.1", "val2.2"},
			},
			metadata2: map[string][]string{
				"key1": {"val1"},
				"key2": {"val2.1", "val2.2"},
			},
			expected: map[string][]string{
				"key1": {"val1"},
				"key2": {"val2.1", "val2.2"},
			},
		},
		{
			name:         "key_missing_in_both",
			metadataKeys: []string{"key1", "key404"},
			metadata1:    map[string][]string{"key1": {"val1"}},
			metadata2:    map[string][]string{"key1": {"val1"}},
			expected:     map[string][]string{"key1": {"val1"}},
		},
		{
			// Only the partition keys are carried over to the merged context,
			// any other metadata is dropped even if it differs.
			name:         "other_metadata_is_dropped",
			metadataKeys: []string{"key1"},
			metadata1: map[string][]string{
				"key1":  {"val1"},
				"other": {"a"},
			},
			metadata2: map[string][]string{
				"key1":  {"val1"},
				"other": {"b"},
			},
			expected: map[string][]string{"key1": {"val1"}},
		},
		{
			name:         "different_values",
			metadataKeys: []string{"key1"},
			metadata1:    map[string][]string{"key1": {"val1"}},
			metadata2:    map[string][]string{"key1": {"val2"}},
			expectPanic:  "unexpected client metadata found when merging context for key key1",
		},
		{
			name:         "different_number_of_values",
			metadataKeys: []string{"key1"},
			metadata1:    map[string][]string{"key1": {"val1"}},
			metadata2:    map[string][]string{"key1": {"val1", "val2"}},
			expectPanic:  "unexpected client metadata found when merging context for key key1",
		},
		{
			name:         "key_missing_in_one",
			metadataKeys: []string{"key1"},
			metadata1:    map[string][]string{"key1": {"val1"}},
			metadata2:    map[string][]string{},
			expectPanic:  "unexpected client metadata found when merging context for key key1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := metadataKeysPartitioner{keys: tc.metadataKeys}
			ctx1 := client.NewContext(t.Context(), client.Info{
				Metadata: client.NewMetadata(tc.metadata1),
			})
			ctx2 := client.NewContext(t.Context(), client.Info{
				Metadata: client.NewMetadata(tc.metadata2),
			})

			if tc.expectPanic != "" {
				assert.PanicsWithError(t, tc.expectPanic, func() {
					p.MergeCtx(ctx1, ctx2)
				})
				return
			}

			merged := client.FromContext(p.MergeCtx(ctx1, ctx2)).Metadata
			actual := make(map[string][]string)
			for k := range merged.Keys() {
				actual[k] = merged.Get(k)
			}
			assert.Equal(t, tc.expected, actual)

			// Contexts that can be merged must share the same partition key,
			// and the merged context must keep that key.
			assert.Equal(t, p.GetKey(ctx1, nil), p.GetKey(ctx2, nil))
			assert.Equal(t, p.GetKey(ctx1, nil), p.GetKey(p.MergeCtx(ctx1, ctx2), nil))
		})
	}
}

func BenchmarkGetKey(b *testing.B) {
	p := metadataKeysPartitioner{keys: []string{"key1", "key2"}}
	ctx := client.NewContext(b.Context(), client.Info{
		Metadata: client.NewMetadata(map[string][]string{
			"key1": {"val1"},
			"key2": {"val2.1", "val2.2", "val2.3"},
		}),
	})

	b.ReportAllocs()

	for b.Loop() {
		_ = p.GetKey(ctx, nil)
	}
}
