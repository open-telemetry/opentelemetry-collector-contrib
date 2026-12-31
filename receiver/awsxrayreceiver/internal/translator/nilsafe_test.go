// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package translator

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/xray/telemetry"
)

// X-Ray segments arrive over UDP and are unvalidated beyond the root
// Segment.Validate() call. A crafted segment, subsegment or exception must
// never panic the translator (and therefore the whole collector process).
func TestToTracesDoesNotPanicOnMalformedInput(t *testing.T) {
	// A well-formed root segment that passes Segment.Validate().
	const validRoot = `"name":"root","id":"1234567890abcdef","start_time":1.0,"trace_id":"1-58406520-a006649127e371903a2de979"`

	tests := []struct {
		name      string
		body      string
		expectErr bool
	}{
		{
			name:      "subsegment without a name is rejected, not a panic",
			body:      `{` + validRoot + `,"subsegments":[{"id":"1234567890abcdef","start_time":1.0}]}`,
			expectErr: true,
		},
		{
			name:      "subsegment without an id is rejected, not a panic",
			body:      `{` + validRoot + `,"subsegments":[{"name":"child","start_time":1.0}]}`,
			expectErr: true,
		},
		{
			name:      "nested subsegment without a name is rejected, not a panic",
			body:      `{` + validRoot + `,"subsegments":[{"name":"child","id":"1234567890abcdef","start_time":1.0,"subsegments":[{"id":"1234567890abcdef","start_time":1.0}]}]}`,
			expectErr: true,
		},
		{
			name:      "exception without an id is tolerated",
			body:      `{` + validRoot + `,"cause":{"exceptions":[{}]}}`,
			expectErr: false,
		},
		{
			name:      "exception without an id inside a named subsegment is tolerated",
			body:      `{` + validRoot + `,"subsegments":[{"name":"child","id":"1234567890abcdef","start_time":1.0,"cause":{"exceptions":[{"message":"boom"}]}}]}`,
			expectErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			recorder := telemetry.NewRecorder()
			require.NotPanics(t, func() {
				_, _, err := ToTraces([]byte(tc.body), recorder)
				if tc.expectErr {
					assert.Error(t, err)
				} else {
					assert.NoError(t, err)
				}
			})
		})
	}
}
