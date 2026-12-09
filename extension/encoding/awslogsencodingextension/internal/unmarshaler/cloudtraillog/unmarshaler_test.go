// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cloudtraillog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/featuregate"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/awslogsencodingextension/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/plogtest"
)

const filesDirectory = "testdata"

func TestCloudTrailLogUnmarshaler_UnmarshalAWSLogs_Valid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		inputLogsFile  string
		outputLogsFile string
		userIDFeature  bool
	}{
		{
			name:           "Valid with CloudTrailUserIdentityPrefixFeatureGate disabled",
			inputLogsFile:  "cloudtrail_log.json",
			outputLogsFile: "cloudtrail_log_expected.yaml",
			userIDFeature:  false,
		},
		{
			name:           "Valid with CloudTrailUserIdentityPrefixFeatureGate enabled",
			inputLogsFile:  "cloudtrail_log.json",
			outputLogsFile: "cloudtrail_log_expected_with_uid_feature.yaml",
			userIDFeature:  true,
		},
		{
			name:           "Valid CloudWatch subscription filter format",
			inputLogsFile:  "cloudtrail_log_cw.json",
			outputLogsFile: "cloudtrail_log_cw_expected.yaml",
			userIDFeature:  true,
		},
		{
			name:           "Valid CloudWatch subscription filter format with reordered keys",
			inputLogsFile:  "cloudtrail_log_cw_reordered.json",
			outputLogsFile: "cloudtrail_log_cw_reordered_expected.yaml",
			userIDFeature:  true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, test.userIDFeature)
			reader := readLogFile(t, filesDirectory, test.inputLogsFile)
			logs, err := unmarshaler.UnmarshalAWSLogs(reader)
			require.NoError(t, err)

			// Read the expected logs from the file
			expectedLogs, err := golden.ReadLogs(filepath.Join(filesDirectory, test.outputLogsFile))
			require.NoError(t, err)

			compareOptions := []plogtest.CompareLogsOption{
				plogtest.IgnoreResourceLogsOrder(),
				plogtest.IgnoreScopeLogsOrder(),
				plogtest.IgnoreLogRecordsOrder(),
			}

			require.NoError(t, plogtest.CompareLogs(expectedLogs, logs, compareOptions...))
		})
	}
}

func TestCloudTrailLogUnmarshaler_UnmarshalAWSLogs_EmptyRecords(t *testing.T) {
	t.Parallel()
	unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)
	reader := readLogFile(t, filesDirectory, "cloudtrail_log_empty.json")
	logs, err := unmarshaler.UnmarshalAWSLogs(reader)
	require.NoError(t, err)

	// Read the expected logs from the file
	expectedLogs, err := golden.ReadLogs(filepath.Join(filesDirectory, "cloudtrail_log_empty_expected.yaml"))
	require.NoError(t, err)

	compareOptions := []plogtest.CompareLogsOption{
		plogtest.IgnoreResourceLogsOrder(),
		plogtest.IgnoreScopeLogsOrder(),
		plogtest.IgnoreLogRecordsOrder(),
	}

	require.NoError(t, plogtest.CompareLogs(expectedLogs, logs, compareOptions...))
}

func TestCloudtrailLogUnmarshaler_UnmarshalAWSDigest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		logFile      string
		expectedFile string
	}{
		{
			name:         "Empty Digest",
			logFile:      "cloudtrail_digest_empty.json",
			expectedFile: "cloudtrail_digest_empty_expected.yaml",
		},
		{
			name:         "Complete digest",
			logFile:      "cloudtrail_digest.json",
			expectedFile: "cloudtrail_digest_expected.yaml",
		},
	}

	unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := readLogFile(t, filesDirectory, tt.logFile)
			logs, err := unmarshaler.UnmarshalAWSLogs(content)
			require.NoError(t, err)

			expectedLogs, err := golden.ReadLogs(filepath.Join(filesDirectory, tt.expectedFile))
			require.NoError(t, err)

			compareLogsOptions := []plogtest.CompareLogsOption{
				plogtest.IgnoreResourceLogsOrder(),
				plogtest.IgnoreScopeLogsOrder(),
				plogtest.IgnoreLogRecordsOrder(),
			}

			require.NoError(t, plogtest.CompareLogs(expectedLogs, logs, compareLogsOptions...))
		})
	}
}

func TestNewLogsDecoder(t *testing.T) {
	directory := "testdata/stream"
	expectPattern := "cloudtrail_log_expect_%d.yaml"

	tests := []struct {
		name   string
		offset int64
	}{
		{
			name:   "Normal streaming",
			offset: 0,
		},
		{
			name:   "Streaming with offset",
			offset: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := readLogFile(t, directory, "cloudtrail_log.json")
			unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)

			// flush each record and start with defined offset
			streamer, err := unmarshaler.NewLogsDecoder(content, encoding.WithFlushItems(1), encoding.WithOffset(tt.offset))
			require.NoError(t, err)

			index := tt.offset
			for {
				index++
				var logs plog.Logs
				logs, err = streamer.DecodeLogs()
				if err != nil {
					if errors.Is(err, io.EOF) {
						break
					}

					t.Errorf("failed to unmarshal log %d: %v", index, err)
				}

				var expectedLogs plog.Logs
				expectedLogs, err = golden.ReadLogs(filepath.Join(directory, fmt.Sprintf(expectPattern, index)))
				require.NoError(t, err)
				require.NoError(t, plogtest.CompareLogs(expectedLogs, logs, plogtest.IgnoreResourceLogsOrder()))
				require.Equal(t, index, streamer.Offset())
			}

			// expect EOF after all logs are read
			_, err = streamer.DecodeLogs()
			require.ErrorIs(t, err, io.EOF)
		})
	}
}

func TestNewLogsDecoder_offsetForFormats(t *testing.T) {
	tests := []struct {
		name          string
		inputLogsFile string
		offset        int64
	}{
		{
			name:          "Valid CloudTrail from CloudWatch subscription filter",
			inputLogsFile: "cloudtrail_log_cw.json",
			offset:        1878, // byte length of the input
		},
		{
			name:          "Valid CloudTrail digest record",
			inputLogsFile: "cloudtrail_digest.json",
			offset:        1214, // byte length of the input
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := readLogFile(t, filesDirectory, tt.inputLogsFile)
			unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)

			// Derive decoder with a non-zero offset
			streamer, err := unmarshaler.NewLogsDecoder(content, encoding.WithOffset(50))
			require.NoError(t, err)

			_, err = streamer.DecodeLogs()
			require.ErrorIs(t, err, io.EOF)

			require.Equal(t, tt.offset, streamer.Offset())
		})
	}
}

func TestCloudTrailLogUnmarshaler_UnmarshalAWSLogs_InvalidJSON(t *testing.T) {
	t.Parallel()
	unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)
	reader := bytes.NewReader([]byte(`{invalid-json}`))
	_, err := unmarshaler.UnmarshalAWSLogs(reader)
	require.ErrorContains(t, err, "failed to extract the first JSON key")
}

func TestCloudTrailLogUnmarshaler_UnmarshalAWSLogs_NullResource(t *testing.T) {
	t.Parallel()
	unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)
	reader := bytes.NewReader([]byte(`{
		"Records": [{
			"eventTime": "2024-01-01T00:00:00Z",
			"eventSource": "test.amazonaws.com",
			"eventName": "TestEvent",
			"resources": [null, {"ARN": "arn:aws:s3:::bucket", "type": "AWS::S3::Bucket"}, null]
		}]
	}`))

	var logs plog.Logs
	var err error
	require.NotPanics(t, func() { logs, err = unmarshaler.UnmarshalAWSLogs(reader) })
	require.NoError(t, err)
	require.Equal(t, 1, logs.LogRecordCount())

	val, ok := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Attributes().Get("aws.resources")
	require.True(t, ok)
	require.Equal(t, 1, val.Slice().Len())
	arn, _ := val.Slice().At(0).Map().Get("arn")
	require.Equal(t, "arn:aws:s3:::bucket", arn.Str())
}

func TestCloudTrailLogUnmarshaler_UnmarshalAWSLogs_InvalidTimestamp(t *testing.T) {
	t.Parallel()
	unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)
	reader := bytes.NewReader([]byte(`{
		"Records": [{
			"eventTime": "invalid-timestamp",
			"eventSource": "test.amazonaws.com",
			"eventName": "TestEvent"
		}]
	}`))
	_, err := unmarshaler.UnmarshalAWSLogs(reader)
	require.ErrorContains(t, err, "failed to parse timestamp of log")
}

func TestCloudTrailLogUnmarshaler_UnmarshalAWSLogs_ReadError(t *testing.T) {
	t.Parallel()
	unmarshaler := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test-version"}, false)
	reader := &errorReader{err: errors.New("read failed")}
	_, err := unmarshaler.UnmarshalAWSLogs(reader)
	require.ErrorContains(t, err, "failed to peek into CloudTrail log")
}

func TestExtractTLSVersion(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		input    string
		expected string
	}{
		"TLSv1.2_format":    {"TLSv1.2", "1.2"},
		"TLSv1.3_format":    {"TLSv1.3", "1.3"},
		"TLSv1.0_format":    {"TLSv1.0", "1.0"},
		"already_extracted": {"1.2", "1.2"},
		"empty_string":      {"", ""},
		"short_string":      {"TLS", "TLS"},
		"no_TLSv_prefix":    {"SSL3.0", "SSL3.0"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			result := extractTLSVersion(test.input)
			require.Equal(t, test.expected, result)
		})
	}
}

func TestExtractFirstKey(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		expectedKey string
		expectError string
	}{
		{
			name:        "Minified JSON",
			input:       `{"key", "value"}`,
			expectedKey: "key",
		},
		{
			name: "Formatted JSON",
			input: `{
						"key", "value"
					}`,
			expectedKey: "key",
		},
		{
			name: "Formatted multi-key returns first key",
			input: `{
						"keyA", "value",
						"keyB", "value"
					}`,
			expectedKey: "keyA",
		},
		{
			name:        "Key with array",
			input:       `{"key" : [] }`,
			expectedKey: "key",
		},
		{
			name:        "Invalid JSON - non JSON input",
			input:       `Key value`,
			expectError: "invalid JSON payload, failed to find the JSON opening",
		},
		{
			name:        "Invalid format - malformed with no proper elements",
			input:       `{ key }`,
			expectError: "invalid JSON payload, expected a JSON key but found none",
		},
		{
			name:        "Invalid format - incomplete JSON object",
			input:       `{ "key }`,
			expectError: "invalid JSON payload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, err := extractFirstKey([]byte(tt.input))
			if tt.expectError != "" {
				require.ErrorContains(t, err, tt.expectError)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.expectedKey, key)
			}
		})
	}
}

func TestCloudWatchKeyOrdering(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		expectKey string
	}{
		{
			name:      "messageType first",
			input:     `{"messageType":"DATA_MESSAGE","owner":"123456789010","logGroup":"/aws/cloudtrail/logs"}`,
			expectKey: "messageType",
		},
		{
			name:      "owner first",
			input:     `{"owner":"123456789010","messageType":"DATA_MESSAGE","logGroup":"/aws/cloudtrail/logs"}`,
			expectKey: "owner",
		},
		{
			name:      "logGroup first",
			input:     `{"logGroup":"/aws/cloudtrail/logs","messageType":"DATA_MESSAGE","owner":"123456789010"}`,
			expectKey: "logGroup",
		},
		{
			name:      "logStream first",
			input:     `{"logStream":"stream","messageType":"DATA_MESSAGE","owner":"123456789010"}`,
			expectKey: "logStream",
		},
		{
			name:      "subscriptionFilters first",
			input:     `{"subscriptionFilters":[],"messageType":"DATA_MESSAGE","owner":"123456789010"}`,
			expectKey: "subscriptionFilters",
		},
		{
			name:      "logEvents first",
			input:     `{"logEvents":[],"messageType":"DATA_MESSAGE","owner":"123456789010"}`,
			expectKey: "logEvents",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Verify the first key is what we expect
			firstKey, err := extractFirstKey([]byte(tt.input))
			require.NoError(t, err)
			require.Equal(t, tt.expectKey, firstKey)

			// Verify isCloudWatchKey recognizes it
			require.True(t, isCloudWatchKey(firstKey), "isCloudWatchKey should return true for %s", firstKey)
		})
	}
}

// errorReader is a reader that always returns an error
type errorReader struct {
	err error
}

func (r *errorReader) Read(_ []byte) (int, error) {
	return 0, r.err
}

func readLogFile(t *testing.T, dir, file string) io.Reader {
	data, err := os.ReadFile(filepath.Join(dir, file))
	require.NoError(t, err)
	return bytes.NewReader(data)
}

func TestRPCAttributeFeatureGates(t *testing.T) {
	// not parallel: mutates global featuregate registry
	record := &CloudTrailRecord{
		EventVersion: "1.08",
		EventID:      "test-event-id",
		EventName:    "TestAction",
		EventType:    "AwsApiCall",
		EventSource:  "test.amazonaws.com",
	}

	tests := []struct {
		name           string
		emitV1         bool
		dontEmitV0     bool
		wantSystem     bool
		wantService    bool
		wantSystemName bool
		wantMethod     string
	}{
		{
			name:           "neither gate enabled: only v0 attributes",
			wantSystem:     true,
			wantService:    true,
			wantSystemName: false,
			wantMethod:     "TestAction",
		},
		{
			name:           "emit v1: both old and new",
			emitV1:         true,
			wantSystem:     true,
			wantService:    true,
			wantSystemName: true,
			wantMethod:     "test.amazonaws.com/TestAction",
		},
		{
			name:           "emit v1 and dont emit v0: only new",
			emitV1:         true,
			dontEmitV0:     true,
			wantSystem:     false,
			wantService:    false,
			wantSystemName: true,
			wantMethod:     "test.amazonaws.com/TestAction",
		},
	}

	origEmitV1 := metadata.ExtensionEncodingAwslogsencodingEmitV1RPCConventionsFeatureGate.IsEnabled()
	origDontEmitV0 := metadata.ExtensionEncodingAwslogsencodingDontEmitV0RPCConventionsFeatureGate.IsEnabled()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := featuregate.GlobalRegistry()
			require.NoError(t, registry.Set(metadata.ExtensionEncodingAwslogsencodingEmitV1RPCConventionsFeatureGate.ID(), tt.emitV1))
			require.NoError(t, registry.Set(metadata.ExtensionEncodingAwslogsencodingDontEmitV0RPCConventionsFeatureGate.ID(), tt.dontEmitV0))
			t.Cleanup(func() {
				require.NoError(t, registry.Set(metadata.ExtensionEncodingAwslogsencodingEmitV1RPCConventionsFeatureGate.ID(), origEmitV1))
				require.NoError(t, registry.Set(metadata.ExtensionEncodingAwslogsencodingDontEmitV0RPCConventionsFeatureGate.ID(), origDontEmitV0))
			})

			u := NewCloudTrailLogUnmarshaler(component.BuildInfo{Version: "test"}, false)
			attrs := pcommon.NewMap()
			u.setLogAttributes(attrs, record)

			_, hasSystem := attrs.Get("rpc.system")
			_, hasService := attrs.Get("rpc.service")
			_, hasSystemName := attrs.Get("rpc.system.name")
			method, hasMethod := attrs.Get("rpc.method")

			require.Equal(t, tt.wantSystem, hasSystem, "rpc.system")
			require.Equal(t, tt.wantService, hasService, "rpc.service")
			require.Equal(t, tt.wantSystemName, hasSystemName, "rpc.system.name")
			require.Equal(t, tt.wantMethod != "", hasMethod, "rpc.method presence")
			if tt.wantMethod != "" {
				require.Equal(t, tt.wantMethod, method.Str(), "rpc.method")
			}
		})
	}
}

func TestFullyQualifiedRPCMethod(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		eventSource string
		eventName   string
		want        string
	}{
		{
			name:        "source and name are qualified",
			eventSource: "ec2.amazonaws.com",
			eventName:   "StartInstances",
			want:        "ec2.amazonaws.com/StartInstances",
		},
		{
			name:      "empty source falls back to bare name",
			eventName: "StartInstances",
			want:      "StartInstances",
		},
		{
			name:        "empty name omits method",
			eventSource: "ec2.amazonaws.com",
			want:        "",
		},
		{
			name: "both empty omits method",
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, fullyQualifiedRPCMethod(tt.eventSource, tt.eventName))
		})
	}
}
