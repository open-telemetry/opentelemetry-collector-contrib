// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package marshaler

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/plog"
)

func Test_RawMarshaler(t *testing.T) {
	tests := []struct {
		name          string
		countExpected *int
		logRecord     func() plog.LogRecord
		marshaled     []byte
		errorExpected bool
	}{
		{
			name: "string",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetStr("foo")
				return lr
			},
			errorExpected: false,
			marshaled:     []byte("\"foo\""),
		},
		{
			name: "[]byte",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetEmptyBytes().FromRaw([]byte("foo"))
				return lr
			},
			errorExpected: false,
			marshaled:     []byte("foo"),
		},
		{
			name: "double",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetDouble(float64(1.64))
				return lr
			},
			errorExpected: false,
			marshaled:     []byte("1.64"),
		},
		{
			name: "int",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetInt(int64(456))
				return lr
			},
			errorExpected: false,
			marshaled:     []byte("456"),
		},
		{
			name: "empty",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				return lr
			},
			countExpected: new(0),
			errorExpected: false,
			marshaled:     []byte{},
		},
		{
			name: "bool",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetBool(false)
				return lr
			},
			errorExpected: false,
			marshaled:     []byte("false"),
		},
		{
			name: "slice",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				slice := lr.Body().SetEmptySlice()
				slice.AppendEmpty().SetStr("foo")
				slice.AppendEmpty().SetStr("bar")
				slice.AppendEmpty().SetBool(false)
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`["foo","bar",false]`),
		},
		{
			name: "map",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				m := lr.Body().SetEmptyMap()
				m.PutStr("foo", "foo")
				m.PutStr("bar", "bar")
				m.PutBool("foobar", false)
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`{"bar":"bar","foo":"foo","foobar":false}`),
		},
		{
			name: "double NaN",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetDouble(math.NaN())
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`"NaN"`),
		},
		{
			name: "double +Inf",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetDouble(math.Inf(1))
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`"Infinity"`),
		},
		{
			name: "double -Inf",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				lr.Body().SetDouble(math.Inf(-1))
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`"-Infinity"`),
		},
		{
			name: "map with NaN",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				m := lr.Body().SetEmptyMap()
				m.PutStr("host", "a")
				m.PutDouble("ratio", math.NaN())
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`{"host":"a","ratio":"NaN"}`),
		},
		{
			name: "slice with +Inf",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				sl := lr.Body().SetEmptySlice()
				sl.AppendEmpty().SetDouble(42)
				sl.AppendEmpty().SetDouble(math.Inf(1))
				sl.AppendEmpty().SetBool(true)
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`[42,"Infinity",true]`),
		},
		{
			name: "slice with -Inf",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				sl := lr.Body().SetEmptySlice()
				sl.AppendEmpty().SetDouble(42)
				sl.AppendEmpty().SetDouble(math.Inf(-1))
				sl.AppendEmpty().SetBool(false)
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`[42,"-Infinity",false]`),
		},
		{
			name: "slice with -Inf nested in map",
			logRecord: func() plog.LogRecord {
				lr := plog.NewLogRecord()
				sl := lr.Body().SetEmptyMap().PutEmptySlice("values")
				sl.AppendEmpty().SetDouble(42)
				sl.AppendEmpty().SetDouble(math.Inf(-1))
				sl.AppendEmpty().SetDouble(1.5)
				return lr
			},
			errorExpected: false,
			marshaled:     []byte(`{"values":[42,"-Infinity",1.5]}`),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := RawLogsMarshaler{}
			logs := plog.NewLogs()
			lr := test.logRecord()
			lr.MoveTo(logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty())
			var values [][]byte
			err := r.MarshalLogs(logs, func(_, value []byte) {
				values = append(values, value)
			})
			if test.errorExpected {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			countExpected := 1
			if test.countExpected != nil {
				countExpected = *test.countExpected
			}
			assert.Len(t, values, countExpected)
			if countExpected > 0 {
				assert.Equal(t, test.marshaled, values[0])
			}
		})
	}
}

func Test_RawMarshaler_NonFiniteInBatch(t *testing.T) {
	logs := plog.NewLogs()
	records := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords()
	records.AppendEmpty().Body().SetStr("first")
	records.AppendEmpty().Body().SetDouble(math.NaN())
	records.AppendEmpty().Body().SetStr("last")

	var values []string
	err := RawLogsMarshaler{}.MarshalLogs(logs, func(_, value []byte) {
		values = append(values, string(value))
	})
	require.NoError(t, err)
	assert.Equal(t, []string{`"first"`, `"NaN"`, `"last"`}, values)
}
