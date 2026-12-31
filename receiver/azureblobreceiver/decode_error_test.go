// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver"

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xstreamencoding"
)

func TestDecoderDoesNotQuarantineDownloadErrors(t *testing.T) {
	for _, downloadErr := range []error{errors.New("connection lost"), io.ErrUnexpectedEOF, context.DeadlineExceeded, errors.Join(io.EOF, errors.New("download failed"))} {
		for _, stage := range []string{"construction", "decode", "eof"} {
			t.Run(fmt.Sprintf("%s/%s", downloadErr, stage), func(t *testing.T) {
				r := newTextReceiver(t, "polling", CompressionNone, newMockBlobClient(), consumertest.NewNop())
				r.logsDecoder = logsDecoderFactoryFunc(func(reader io.Reader, _ ...encoding.DecoderOption) (encoding.LogsDecoder, error) {
					read := func() error {
						_, err := io.ReadAll(reader)
						require.ErrorIs(t, err, downloadErr)
						return errors.New("decoder replaced the I/O error")
					}
					if stage == "construction" {
						return nil, read()
					}
					return xstreamencoding.NewLogsDecoderAdapter(func() (plog.Logs, error) {
						err := read()
						if stage == "eof" {
							err = io.EOF
						}
						return plog.Logs{}, err
					}, func() int64 { return 0 }), nil
				})
				err := r.consumeLogs(t.Context(), failingReader{err: downloadErr})
				require.Error(t, err)
				var decodeErr *blobDecodeError
				assert.NotErrorAs(t, err, &decodeErr)
			})
		}
	}
}

func TestConsumeTracesRejectsOversizedBlob(t *testing.T) {
	component, err := getBlobReceiver(t, "polling")
	require.NoError(t, err)
	r := component.(*blobReceiver)
	sink := new(consumertest.TracesSink)
	r.setNextTracesConsumer(sink)

	err = r.consumeTraces(t.Context(), strings.NewReader(strings.Repeat(" ", maxTraceBlobSize+1)))
	require.ErrorIs(t, err, boundedio.ErrTooLarge)
	require.ErrorAs(t, err, new(*blobDecodeError))
	require.Empty(t, sink.AllTraces())
}

func TestPayloadErrorClassification(t *testing.T) {
	for _, signal := range []string{"logs", "traces"} {
		for _, tt := range []struct {
			name   string
			input  io.Reader
			marked bool
		}{
			{name: "invalid payload", input: strings.NewReader("invalid JSON"), marked: true},
			{name: "download failure", input: failingReader{err: errors.New("download failed")}},
			{name: "interrupted download", input: failingReader{err: io.ErrUnexpectedEOF}},
		} {
			t.Run(signal+"/"+tt.name, func(t *testing.T) {
				component, err := getBlobReceiver(t, "polling")
				require.NoError(t, err)
				r := component.(*blobReceiver)
				r.setNextLogsConsumer(consumertest.NewNop())
				r.setNextTracesConsumer(consumertest.NewNop())
				if signal == "logs" {
					err = r.consumeLogs(t.Context(), tt.input)
				} else {
					err = r.consumeTraces(t.Context(), tt.input)
				}
				require.Error(t, err)
				var decodeErr *blobDecodeError
				assert.Equal(t, tt.marked, errors.As(err, &decodeErr))
			})
		}
	}
}
