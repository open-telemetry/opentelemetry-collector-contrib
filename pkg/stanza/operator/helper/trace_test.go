// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package helper

import (
	"encoding/hex"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
)

func TestValidateDoesntChangeFields(t *testing.T) {
	traceID := entry.NewBodyField("traceID")
	spanID := entry.NewBodyField("spanID")
	traceFlags := entry.NewBodyField("traceFlags")
	parser := TraceParser{
		TraceID: &TraceIDConfig{
			ParseFrom: &traceID,
		},
		SpanID: &SpanIDConfig{
			ParseFrom: &spanID,
		},
		TraceFlags: &TraceFlagsConfig{
			ParseFrom: &traceFlags,
		},
	}
	err := parser.Validate()
	require.NoError(t, err)
	require.Equal(t, &traceID, parser.TraceID.ParseFrom)
	require.Equal(t, &spanID, parser.SpanID.ParseFrom)
	require.Equal(t, &traceFlags, parser.TraceFlags.ParseFrom)
}

func TestValidateSetsDefaultFields(t *testing.T) {
	traceID := entry.NewBodyField("trace_id")
	spanID := entry.NewBodyField("span_id")
	traceFlags := entry.NewBodyField("trace_flags")
	parser := TraceParser{}
	err := parser.Validate()
	require.NoError(t, err)
	require.Equal(t, &traceID, parser.TraceID.ParseFrom)
	require.Equal(t, &spanID, parser.SpanID.ParseFrom)
	require.Equal(t, &traceFlags, parser.TraceFlags.ParseFrom)
}

func TestTraceParserParseLengths(t *testing.T) {
	const (
		validTraceID    = "480140f3d770a5ae32f0a22b6a812cff"
		validSpanID     = "92c3792d54ba94f3"
		validTraceFlags = "01"
	)

	mustHex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		require.NoError(t, err)
		return b
	}

	cases := []struct {
		name           string
		record         map[string]any
		expectErr      bool
		expectTraceID  []byte
		expectSpanID   []byte
		expectFlags    []byte
		expectErrField string
	}{
		{
			name: "valid lowercase",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     validSpanID,
				"trace_flags": validTraceFlags,
			},
			expectTraceID: mustHex(validTraceID),
			expectSpanID:  mustHex(validSpanID),
			expectFlags:   mustHex(validTraceFlags),
		},
		{
			name: "valid uppercase and zero flags",
			record: map[string]any{
				"trace_id":    strings.ToUpper(validTraceID),
				"span_id":     strings.ToUpper(validSpanID),
				"trace_flags": "00",
			},
			expectTraceID: mustHex(validTraceID),
			expectSpanID:  mustHex(validSpanID),
			expectFlags:   []byte{0x00},
		},
		{
			name:   "absent fields",
			record: map[string]any{},
		},
		{
			name: "short trace_id",
			record: map[string]any{
				"trace_id":    "abcd",
				"span_id":     validSpanID,
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectSpanID:   mustHex(validSpanID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "trace_id",
		},
		{
			name: "long trace_id",
			record: map[string]any{
				"trace_id":    validTraceID + "0123456789",
				"span_id":     validSpanID,
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectSpanID:   mustHex(validSpanID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "trace_id",
		},
		{
			name: "empty trace_id",
			record: map[string]any{
				"trace_id":    "",
				"span_id":     validSpanID,
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectSpanID:   mustHex(validSpanID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "trace_id",
		},
		{
			name: "odd length trace_id",
			record: map[string]any{
				"trace_id":    validTraceID[:31],
				"span_id":     validSpanID,
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectSpanID:   mustHex(validSpanID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "trace_id",
		},
		{
			name: "non-hex trace_id of valid length",
			record: map[string]any{
				"trace_id":    strings.Repeat("z", 32),
				"span_id":     validSpanID,
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectSpanID:   mustHex(validSpanID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "trace_id",
		},
		{
			name: "short span_id",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     "92c3792d0ed1",
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "span_id",
		},
		{
			name: "very short span_id",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     "12",
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "span_id",
		},
		{
			name: "long span_id",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     validSpanID + "abcd",
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "span_id",
		},
		{
			name: "empty span_id",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     "",
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "span_id",
		},
		{
			name: "odd length span_id",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     validSpanID[:15],
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "span_id",
		},
		{
			name: "non-hex span_id of valid length",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     strings.Repeat("z", 16),
				"trace_flags": validTraceFlags,
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectFlags:    mustHex(validTraceFlags),
			expectErrField: "span_id",
		},
		{
			name: "empty trace_flags",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     validSpanID,
				"trace_flags": "",
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectSpanID:   mustHex(validSpanID),
			expectErrField: "trace_flags",
		},
		{
			name: "odd length trace_flags",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     validSpanID,
				"trace_flags": "1",
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectSpanID:   mustHex(validSpanID),
			expectErrField: "trace_flags",
		},
		{
			name: "long trace_flags",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     validSpanID,
				"trace_flags": "0102",
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectSpanID:   mustHex(validSpanID),
			expectErrField: "trace_flags",
		},
		{
			name: "non-hex trace_flags of valid length",
			record: map[string]any{
				"trace_id":    validTraceID,
				"span_id":     validSpanID,
				"trace_flags": "zz",
			},
			expectErr:      true,
			expectTraceID:  mustHex(validTraceID),
			expectSpanID:   mustHex(validSpanID),
			expectErrField: "trace_flags",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parser := NewTraceParser()
			require.NoError(t, parser.Validate())

			ent := entry.New()
			ent.Body = tc.record
			original := maps.Clone(tc.record)

			err := parser.Parse(ent)
			if tc.expectErr {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.expectErrField)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.expectTraceID, ent.TraceID)
			require.Equal(t, tc.expectSpanID, ent.SpanID)
			require.Equal(t, tc.expectFlags, ent.TraceFlags)
			require.Equal(t, original, ent.Body)
		})
	}
}
