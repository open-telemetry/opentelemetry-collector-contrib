// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter

import (
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
)

func TestExtractDocumentID(t *testing.T) {
	attrs := pcommon.NewMap()
	attrs.PutStr("my.doc.id", "doc-123")
	attrs.PutStr("other.attr", "value")

	tests := []struct {
		name     string
		attrName string
		expected string
	}{
		{name: "found", attrName: "my.doc.id", expected: "doc-123"},
		{name: "not found", attrName: "missing.attr", expected: ""},
		{name: "empty attr name", attrName: "", expected: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, extractDocumentID(attrs, tt.attrName))
		})
	}
}

func TestWrapUpdateBody(t *testing.T) {
	doc := []byte(`{"field":"value"}`)

	tests := []struct {
		name     string
		upsert   bool
		expected string
	}{
		{
			name:     "plain update",
			upsert:   false,
			expected: `{"doc":{"field":"value"}}`,
		},
		{
			name:     "upsert",
			upsert:   true,
			expected: `{"doc":{"field":"value"},"doc_as_upsert":true}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reader := wrapUpdateBody(doc, tt.upsert)
			got, err := io.ReadAll(reader)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, string(got))
		})
	}
}
