// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package supervisor

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/buffer"
	"go.uber.org/zap/zapcore"
)

func TestWindowsEventLogCoreWriteEncodingFailure(t *testing.T) {
	encodeErr := errors.New("failed to encode entry")
	warningErr := errors.New("failed to write warning")
	tests := []struct {
		name       string
		warningErr error
	}{
		{
			name: "warning succeeds",
		},
		{
			name:       "warning fails",
			warningErr: warningErr,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			eventLog := &fakeEventLogWriter{warningErr: tt.warningErr}
			core := windowsEventLogCore{
				core:    zapcore.NewNopCore(),
				elog:    eventLog,
				encoder: failingEncoder{Encoder: zapcore.NewConsoleEncoder(zap.NewProductionEncoderConfig()), err: encodeErr},
			}

			err := core.Write(zapcore.Entry{}, nil)

			require.Equal(t, 1, eventLog.warningCalls)
			require.ErrorIs(t, err, encodeErr)
			if tt.warningErr == nil {
				require.Same(t, encodeErr, err)
				return
			}
			require.ErrorIs(t, err, tt.warningErr)
		})
	}
}

type failingEncoder struct {
	zapcore.Encoder
	err error
}

func (e failingEncoder) EncodeEntry(zapcore.Entry, []zapcore.Field) (*buffer.Buffer, error) {
	return nil, e.err
}

type fakeEventLogWriter struct {
	warningCalls int
	warningErr   error
}

func (*fakeEventLogWriter) Info(uint32, string) error {
	return nil
}

func (w *fakeEventLogWriter) Warning(uint32, string) error {
	w.warningCalls++
	return w.warningErr
}

func (*fakeEventLogWriter) Error(uint32, string) error {
	return nil
}
