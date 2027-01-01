// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package upload

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tilinna/clock"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
)

func TestNewS3Manager(t *testing.T) {
	t.Parallel()

	sm := NewS3Manager(
		zap.NewNop(),
		"my-bucket",
		&PartitionKeyBuilder{},
		s3.New(s3.Options{}),
		"STANDARD",
		WithACL(s3types.ObjectCannedACLPrivate),
	)

	require.NotNil(t, sm, "Must have a valid client returned")
	payload := []byte("hello world")
	content, err := sm.(*s3manager).contentBuffer(payload)
	require.NoError(t, err)
	require.Equal(t, payload, content.Bytes())
	assert.Same(t, &payload[0], &content.Bytes()[0], "Uncompressed uploads should reuse the payload")
}

func TestS3ManagerUpload(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name         string
		handler      func(t *testing.T) http.Handler
		compression  configcompression.Type
		level        configcompression.Level
		data         []byte
		errVal       string
		storageClass string
		uploadOpts   *UploadOptions
	}{
		{
			name: "successful upload",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					data, err := io.ReadAll(r.Body)
					assert.NoError(t, err)
					assert.Equal(t, "hello world", string(data))
					assert.Empty(t, r.Header.Get("Content-Encoding"))
					_ = r.Body.Close()

					assert.Equal(
						t,
						"/my-bucket/telemetry/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics",
						r.URL.Path,
						"Must match the expected path",
					)
				})
			},
			compression: configcompression.Type(""),
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  nil,
		},
		{
			name: "successful compression upload gzip",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					assert.Equal(
						t,
						"/my-bucket/telemetry/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics.gz",
						r.URL.Path,
						"Must match the expected path",
					)

					gr, err := gzip.NewReader(r.Body)
					assert.Equal(t, "gzip", r.Header.Get("Content-Encoding"))
					if !assert.NoError(t, err, "Must not error creating gzip reader") {
						return
					}

					data, err := io.ReadAll(gr)
					assert.Equal(t, []byte("hello world"), data, "Must match the expected data")
					assert.NoError(t, err, "Must not error reading data from reader")

					_ = gr.Close()
					_ = r.Body.Close()
				})
			},
			compression: configcompression.TypeGzip,
			level:       configcompression.DefaultCompressionLevel,
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  nil,
		},
		{
			name: "successful compression upload zstd",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					assert.Equal(
						t,
						"/my-bucket/telemetry/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics.zst",
						r.URL.Path,
						"Must match the expected path",
					)

					reader, err := zstd.NewReader(r.Body)
					assert.Equal(t, "zstd", r.Header.Get("Content-Encoding"))
					if !assert.NoError(t, err, "Must not error creating zstd reader") {
						return
					}

					data, err := io.ReadAll(reader)
					assert.Equal(t, []byte("hello world"), data, "Must match the expected data")
					assert.NoError(t, err, "Must not error reading data from reader")

					reader.Close()
					_ = r.Body.Close()
				})
			},
			compression: configcompression.TypeZstd,
			level:       3,
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  nil,
		},
		{
			name: "no data upload",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					assert.Fail(t, "Must not call handler when no data is provided")
					w.WriteHeader(http.StatusBadRequest)
				})
			},
			data:       nil,
			errVal:     "",
			uploadOpts: nil,
		},
		{
			name: "failed upload",
			handler: func(_ *testing.T) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					http.Error(w, "Invalid ARN provided", http.StatusUnauthorized)
				})
			},
			data:       []byte("good payload"),
			errVal:     "operation error S3: PutObject, https response error StatusCode: 401, RequestID: , HostID: , api error Unauthorized: Unauthorized",
			uploadOpts: nil,
		},
		{
			name: "STANDARD_IA storage class",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					// Example of validating that the S3 storage class header is set correctly
					assert.Equal(t, "STANDARD_IA", r.Header.Get("x-amz-storage-class"))
				})
			},
			storageClass: "STANDARD_IA",
			data:         []byte("some data"),
			errVal:       "",
			uploadOpts:   nil,
		},
		{
			name: "upload with s3 prefix from resource attrbuites",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					assert.Equal(
						t,
						"/my-bucket/foo-prefix-resource/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics",
						r.URL.Path,
						"Must match the expected path",
					)
				})
			},
			compression: configcompression.Type(""),
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  &UploadOptions{OverridePrefix: "foo-prefix-resource"},
		},
		{
			name: "upload with s3 prefix from resource attrbuites empty",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					assert.Equal(
						t,
						"/my-bucket/telemetry/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics",
						r.URL.Path,
						"Must match the expected path",
					)
				})
			},
			compression: configcompression.Type(""),
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  &UploadOptions{OverridePrefix: ""},
		},
		{
			name: "upload with s3 bucket from resource attributes",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					assert.Equal(
						t,
						"/custom-bucket/telemetry/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics",
						r.URL.Path,
						"Must match the expected path with custom bucket",
					)
				})
			},
			compression: configcompression.Type(""),
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  &UploadOptions{OverrideBucket: "custom-bucket"},
		},
		{
			name: "upload with s3 bucket and prefix from resource attributes",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					assert.Equal(
						t,
						"/custom-bucket/custom-prefix/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics",
						r.URL.Path,
						"Must match the expected path with custom bucket and prefix",
					)
				})
			},
			compression: configcompression.Type(""),
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  &UploadOptions{OverrideBucket: "custom-bucket", OverridePrefix: "custom-prefix"},
		},
		{
			name: "upload with s3 bucket override empty",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					assert.Equal(
						t,
						"/my-bucket/telemetry/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics",
						r.URL.Path,
						"Must match the expected path with default bucket when override is empty",
					)
				})
			},
			compression: configcompression.Type(""),
			data:        []byte("hello world"),
			errVal:      "",
			uploadOpts:  &UploadOptions{OverrideBucket: ""},
		},
		{
			name: "upload with s3 bucket override and custom storage class",
			handler: func(t *testing.T) http.Handler {
				return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					_ = r.Body.Close()

					assert.Equal(
						t,
						"/custom-bucket/telemetry/year=2024/month=01/day=10/hour=10/minute=30/signal-data-noop_random.metrics",
						r.URL.Path,
						"Must match the expected path with custom bucket",
					)
					assert.Equal(t, "STANDARD_IA", r.Header.Get("x-amz-storage-class"), "Must have correct storage class header")
				})
			},
			compression:  configcompression.Type(""),
			data:         []byte("hello world"),
			errVal:       "",
			storageClass: "STANDARD_IA",
			uploadOpts:   &UploadOptions{OverrideBucket: "custom-bucket"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(tc.handler(t))
			t.Cleanup(s.Close)

			opts := []ManagerOpt{WithACL(s3types.ObjectCannedACLPrivate)}
			if tc.compression.IsCompressed() {
				writer, err := xcompression.NewWriterFactory().NewWriter(tc.compression, configcompression.CompressionParams{Level: tc.level})
				require.NoError(t, err)
				opts = append(opts, WithCompressionWriter(writer))
			}
			sm := NewS3Manager(
				zap.NewNop(),
				"my-bucket",
				&PartitionKeyBuilder{
					PartitionPrefix: "telemetry",
					PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
					FilePrefix:      "signal-data-",
					Metadata:        "noop",
					FileFormat:      "metrics",
					Compression:     tc.compression,
					UniqueKeyFunc: func() string {
						return "random"
					},
				},
				s3.New(s3.Options{
					BaseEndpoint: aws.String(s.URL),
					Region:       "local",
				}),
				"STANDARD_IA",
				opts...,
			)

			// Using a mocked virtual clock to fix the timestamp used
			// to reduce the potential of flaky tests
			mc := clock.NewMock(time.Date(2024, 0o1, 10, 10, 30, 40, 100, time.Local))

			err := sm.Upload(clock.Context(t.Context(), mc), tc.data, tc.uploadOpts)
			if tc.errVal != "" {
				assert.EqualError(t, err, tc.errVal, "Must match the expected error")
			} else {
				assert.NoError(t, err, "Must not have return an error")
			}
		})
	}
}

func TestS3ManagerUploadRequestChecksumCalculation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                string
		checksumCalculation aws.RequestChecksumCalculation
		wantChecksumAlgo    string
	}{
		{
			name:                "when supported sends CRC32 checksum",
			checksumCalculation: aws.RequestChecksumCalculationWhenSupported,
			wantChecksumAlgo:    "CRC32",
		},
		{
			name:                "when required omits checksum",
			checksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			wantChecksumAlgo:    "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var gotChecksumAlgo string
			s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				gotChecksumAlgo = r.Header.Get("X-Amz-Sdk-Checksum-Algorithm")
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
			}))
			t.Cleanup(s.Close)

			sm := NewS3Manager(
				zap.NewNop(),
				"my-bucket",
				&PartitionKeyBuilder{
					PartitionPrefix:       "telemetry",
					PartitionFormat:       "year=%Y",
					FilePrefix:            "signal-data-",
					FileFormat:            "metrics",
					UniqueKeyFunc:         func() string { return "random" },
					PartitionTimeLocation: time.Local,
				},
				s3.New(s3.Options{
					BaseEndpoint:               aws.String(s.URL),
					Region:                     "local",
					RequestChecksumCalculation: tc.checksumCalculation,
				}),
				"STANDARD",
			)

			err := sm.Upload(t.Context(), []byte("hello world"), nil)
			assert.NoError(t, err)
			// If the transfer manager did not take the setting from the client,
			// this header would still come back as CRC32 even when we asked for
			// "when required".
			assert.Equal(t, tc.wantChecksumAlgo, gotChecksumAlgo)
		})
	}
}

func TestS3ManagerUploadSSE(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		opts      []ManagerOpt
		wantSSE   string
		wantKeyID string
		wantNoSSE bool
	}{
		{name: "unset", wantNoSSE: true},
		{
			name:    "AES256",
			opts:    []ManagerOpt{WithSSE(s3types.ServerSideEncryptionAes256)},
			wantSSE: "AES256",
		},
		{
			name: "aws:kms with key",
			opts: []ManagerOpt{
				WithSSE(s3types.ServerSideEncryptionAwsKms),
				WithSSEKMSKeyID("my-key"),
			},
			wantSSE:   "aws:kms",
			wantKeyID: "my-key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				_ = r.Body.Close()
				if tc.wantNoSSE {
					assert.Empty(t, r.Header.Get("x-amz-server-side-encryption"))
					assert.Empty(t, r.Header.Get("x-amz-server-side-encryption-aws-kms-key-id"))
					return
				}
				assert.Equal(t, tc.wantSSE, r.Header.Get("x-amz-server-side-encryption"))
				assert.Equal(t, tc.wantKeyID, r.Header.Get("x-amz-server-side-encryption-aws-kms-key-id"))
			}))
			t.Cleanup(s.Close)

			sm := NewS3Manager(
				zap.NewNop(),
				"my-bucket",
				&PartitionKeyBuilder{
					PartitionPrefix: "telemetry",
					PartitionFormat: "year=%Y/month=%m/day=%d/hour=%H/minute=%M",
					FilePrefix:      "signal-data-",
					Metadata:        "noop",
					FileFormat:      "metrics",
					UniqueKeyFunc:   func() string { return "random" },
				},
				s3.New(s3.Options{BaseEndpoint: aws.String(s.URL), Region: "local"}),
				"STANDARD",
				tc.opts...,
			)

			mc := clock.NewMock(time.Date(2024, 1, 10, 10, 30, 40, 100, time.Local))
			require.NoError(t, sm.Upload(clock.Context(t.Context(), mc), []byte("hello world"), nil))
		})
	}
}
