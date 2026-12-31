// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opensearchexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/opensearchexporter"

import (
	"bytes"

	"go.opentelemetry.io/collector/pdata/pcommon"
)

// extractDocumentID reads the document ID from the given attributes using the
// configured attribute name. Returns an empty string when the attribute is not
// found or the attribute name is empty.
func extractDocumentID(attrs pcommon.Map, attrName string) string {
	if attrName == "" {
		return ""
	}
	if v, ok := attrs.Get(attrName); ok {
		return v.AsString()
	}
	return ""
}

// wrapUpdateBody wraps a raw document payload for the OpenSearch bulk update
// action. For a plain update it produces {"doc":<document>}. When upsert is
// true it produces {"doc":<document>,"doc_as_upsert":true}.
func wrapUpdateBody(document []byte, upsert bool) *bytes.Reader {
	const prefix = `{"doc":`
	const suffixPlain = `}`
	const suffixUpsert = `,"doc_as_upsert":true}`

	var buf []byte
	if upsert {
		buf = make([]byte, 0, len(prefix)+len(document)+len(suffixUpsert))
		buf = append(buf, prefix...)
		buf = append(buf, document...)
		buf = append(buf, suffixUpsert...)
	} else {
		buf = make([]byte, 0, len(prefix)+len(document)+len(suffixPlain))
		buf = append(buf, prefix...)
		buf = append(buf, document...)
		buf = append(buf, suffixPlain...)
	}
	return bytes.NewReader(buf)
}
