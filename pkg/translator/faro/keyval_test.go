// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package faro // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/faro"

import (
	"testing"
	"time"

	faroTypes "github.com/grafana/faro/pkg/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExceptionToKeyVal_Category(t *testing.T) {
	for _, tt := range []struct {
		name         string
		exception    faroTypes.Exception
		wantCategory string
		wantFatal    string
	}{
		{
			name:      "category absent",
			exception: faroTypes.Exception{Type: "Error", Value: "boom"},
		},
		{
			name:         "category set",
			exception:    faroTypes.Exception{Type: "Error", Value: "boom", Category: faroTypes.ExceptionCategoryCrash},
			wantCategory: "crash",
		},
		{
			name:         "category and fatal set",
			exception:    faroTypes.Exception{Type: "Error", Value: "boom", Category: faroTypes.ExceptionCategoryCrash, Fatal: true},
			wantCategory: "crash",
			wantFatal:    "true",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kv := exceptionToKeyVal(&tt.exception)

			category, hasCategory := kv.Get(faroExceptionCategory)
			assert.Equal(t, tt.wantCategory != "", hasCategory)
			if hasCategory {
				assert.Equal(t, tt.wantCategory, category)
			}

			fatal, hasFatal := kv.Get(faroExceptionFatal)
			assert.Equal(t, tt.wantFatal != "", hasFatal)
			if hasFatal {
				assert.Equal(t, tt.wantFatal, fatal)
			}
		})
	}
}

func TestExceptionToString_RawStacktrace(t *testing.T) {
	frame := faroTypes.Frame{Function: "foo", Filename: "file.js", Lineno: 1, Colno: 2}
	for _, tt := range []struct {
		name       string
		stacktrace *faroTypes.Stacktrace
		want       string
	}{
		{
			name: "no stacktrace",
			want: "Error: boom",
		},
		{
			name:       "frames only",
			stacktrace: &faroTypes.Stacktrace{Frames: []faroTypes.Frame{frame}},
			want:       "Error: boom\n  at foo (file.js:1:2)",
		},
		{
			name:       "raw only",
			stacktrace: &faroTypes.Stacktrace{Raw: "java.lang.RuntimeException: boom\n\tat com.example.Main.run(Main.java:10)"},
			want:       "java.lang.RuntimeException: boom\n\tat com.example.Main.run(Main.java:10)",
		},
		{
			name:       "frames take precedence over raw",
			stacktrace: &faroTypes.Stacktrace{Frames: []faroTypes.Frame{frame}, Raw: "raw text"},
			want:       "Error: boom\n  at foo (file.js:1:2)",
		},
		{
			name:       "empty raw and no frames",
			stacktrace: &faroTypes.Stacktrace{},
			want:       "Error: boom",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := faroTypes.Exception{Type: "Error", Value: "boom", Stacktrace: tt.stacktrace}
			assert.Equal(t, tt.want, exceptionToString(&e))
		})
	}
}

func TestExceptionCategoryAndRawRoundTrip(t *testing.T) {
	raw := "java.lang.RuntimeException: boom\n\tat com.example.Main.run(Main.java:10)"
	payload := faroTypes.Payload{
		Exceptions: []faroTypes.Exception{{
			Type:       "java.lang.RuntimeException",
			Value:      "boom",
			Timestamp:  time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
			Category:   faroTypes.ExceptionCategoryCrash,
			Stacktrace: &faroTypes.Stacktrace{Raw: raw},
		}},
	}

	logs, err := TranslateToLogs(t.Context(), payload)
	require.NoError(t, err)

	payloads, err := TranslateFromLogs(t.Context(), logs)
	require.NoError(t, err)
	require.Len(t, payloads, 1)
	require.Len(t, payloads[0].Exceptions, 1)

	got := payloads[0].Exceptions[0]
	assert.Equal(t, faroTypes.ExceptionCategoryCrash, got.Category)
	require.NotNil(t, got.Stacktrace)
	assert.Empty(t, got.Stacktrace.Frames)
	assert.Equal(t, raw, got.Stacktrace.Raw)
}
