// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package splunkhecreceiver

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/splunk"
	translator "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/splunk"
)

var defaultTestingHecConfig = &Config{
	HecToOtelAttrs: translator.HecToOtelAttrs{
		Source:     splunk.DefaultSourceLabel,
		SourceType: splunk.DefaultSourceTypeLabel,
		Index:      splunk.DefaultIndexLabel,
		Host:       "host.name",
	},
}

func Test_SplunkHecToLogData(t *testing.T) {
	time := 0.123
	nanoseconds := 123000000

	tests := []struct {
		name      string
		events    []*translator.Event
		output    plog.ResourceLogsSlice
		hecConfig *Config
		wantErr   error
	}{
		{
			name: "happy_path",
			events: []*translator.Event{
				{
					Time:       time,
					Host:       "localhost",
					Source:     "mysource",
					SourceType: "mysourcetype",
					Index:      "myindex",
					Event:      "value",
					Fields: map[string]any{
						"foo": "bar",
					},
				},
			},
			hecConfig: defaultTestingHecConfig,
			output: func() plog.ResourceLogsSlice {
				return createLogsSlice(nanoseconds)
			}(),
			wantErr: nil,
		},
		{
			name: "double",
			events: []*translator.Event{
				{
					Time:       time,
					Host:       "localhost",
					Source:     "mysource",
					SourceType: "mysourcetype",
					Index:      "myindex",
					Event:      12.3,
					Fields: map[string]any{
						"foo": "bar",
					},
				},
			},
			hecConfig: defaultTestingHecConfig,
			output: func() plog.ResourceLogsSlice {
				logsSlice := createLogsSlice(nanoseconds)
				logsSlice.At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetDouble(12.3)
				return logsSlice
			}(),
			wantErr: nil,
		},
		{
			name: "array",
			events: []*translator.Event{
				{
					Time:       time,
					Host:       "localhost",
					Source:     "mysource",
					SourceType: "mysourcetype",
					Index:      "myindex",
					Event:      []any{"foo", "bar"},
					Fields: map[string]any{
						"foo": "bar",
					},
				},
			},
			hecConfig: defaultTestingHecConfig,
			output: func() plog.ResourceLogsSlice {
				logsSlice := createLogsSlice(nanoseconds)
				arrVal := pcommon.NewValueSlice()
				arr := arrVal.Slice()
				arr.AppendEmpty().SetStr("foo")
				arr.AppendEmpty().SetStr("bar")
				arrVal.CopyTo(logsSlice.At(0).ScopeLogs().At(0).LogRecords().At(0).Body())
				return logsSlice
			}(),
			wantErr: nil,
		},
		{
			name: "complex_structure",
			events: []*translator.Event{
				{
					Time:       time,
					Host:       "localhost",
					Source:     "mysource",
					SourceType: "mysourcetype",
					Index:      "myindex",
					Event:      map[string]any{"foos": []any{"foo", "bar", "foobar"}, "bool": false, "someInt": int64(12)},
					Fields: map[string]any{
						"foo": "bar",
					},
				},
			},
			hecConfig: defaultTestingHecConfig,
			output: func() plog.ResourceLogsSlice {
				logsSlice := createLogsSlice(nanoseconds)

				attMap := logsSlice.At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetEmptyMap()
				attMap.PutBool("bool", false)
				foos := attMap.PutEmptySlice("foos")
				foos.EnsureCapacity(3)
				foos.AppendEmpty().SetStr("foo")
				foos.AppendEmpty().SetStr("bar")
				foos.AppendEmpty().SetStr("foobar")
				attMap.PutInt("someInt", 12)

				return logsSlice
			}(),
			wantErr: nil,
		},
		{
			name: "nil_timestamp",
			events: []*translator.Event{
				{
					Host:       "localhost",
					Source:     "mysource",
					SourceType: "mysourcetype",
					Index:      "myindex",
					Event:      "value",
					Fields: map[string]any{
						"foo": "bar",
					},
				},
			},
			hecConfig: defaultTestingHecConfig,
			output: func() plog.ResourceLogsSlice {
				return createLogsSlice(0)
			}(),
			wantErr: nil,
		},
		{
			name: "custom_config_mapping",
			events: []*translator.Event{
				{
					Host:       "localhost",
					Source:     "mysource",
					SourceType: "mysourcetype",
					Index:      "myindex",
					Event:      "value",
					Fields: map[string]any{
						"foo": "bar",
					},
				},
			},
			hecConfig: &Config{
				HecToOtelAttrs: translator.HecToOtelAttrs{
					Source:     "mysource",
					SourceType: "mysourcetype",
					Index:      "myindex",
					Host:       "myhost",
				},
			},
			output: func() plog.ResourceLogsSlice {
				lrs := plog.NewResourceLogsSlice()
				lr := lrs.AppendEmpty()

				lr.Resource().Attributes().PutStr("myhost", "localhost")
				lr.Resource().Attributes().PutStr("mysource", "mysource")
				lr.Resource().Attributes().PutStr("mysourcetype", "mysourcetype")
				lr.Resource().Attributes().PutStr("myindex", "myindex")

				sl := lr.ScopeLogs().AppendEmpty()
				logRecord := sl.LogRecords().AppendEmpty()
				logRecord.Body().SetStr("value")
				logRecord.SetTimestamp(pcommon.Timestamp(0))
				logRecord.Attributes().PutStr("foo", "bar")
				return lrs
			}(),
			wantErr: nil,
		},
		{
			name: "group_events_by_resource_attributes",
			events: []*translator.Event{
				{
					Time:       time,
					Host:       "1",
					Source:     "1",
					SourceType: "1",
					Index:      "1",
					Event:      "Event-1",
					Fields: map[string]any{
						"field": "value1",
					},
				},
				{
					Time:       time,
					Host:       "2",
					Source:     "2",
					SourceType: "2",
					Index:      "2",
					Event:      "Event-2",
					Fields: map[string]any{
						"field": "value2",
					},
				},
				{
					Time:       time,
					Host:       "1",
					Source:     "1",
					SourceType: "1",
					Index:      "1",
					Event:      "Event-3",
					Fields: map[string]any{
						"field": "value1",
					},
				},
				{
					Time:       time,
					Host:       "2",
					Source:     "2",
					SourceType: "2",
					Index:      "2",
					Event:      "Event-4",
					Fields: map[string]any{
						"field": "value2",
					},
				},
				{
					Time:       time,
					Host:       "1",
					Source:     "2",
					SourceType: "1",
					Index:      "2",
					Event:      "Event-5",
					Fields: map[string]any{
						"field": "value1-2",
					},
				},
				{
					Time:       time,
					Host:       "2",
					Source:     "1",
					SourceType: "2",
					Index:      "1",
					Event:      "Event-6",
					Fields: map[string]any{
						"field": "value2-1",
					},
				},
			},
			output: func() plog.ResourceLogsSlice {
				logs := plog.NewLogs()
				{
					lr := logs.ResourceLogs().AppendEmpty()
					updateResourceMap(lr.Resource().Attributes(), "1", "1", "1", "1")
					sl := lr.ScopeLogs().AppendEmpty()
					logRecord := sl.LogRecords().AppendEmpty()
					logRecord.Body().SetStr("Event-1")
					logRecord.SetTimestamp(pcommon.Timestamp(nanoseconds))
					logRecord.Attributes().PutStr("field", "value1")

					logRecord = sl.LogRecords().AppendEmpty()
					logRecord.Body().SetStr("Event-3")
					logRecord.SetTimestamp(pcommon.Timestamp(nanoseconds))
					logRecord.Attributes().PutStr("field", "value1")
				}
				{
					lr := logs.ResourceLogs().AppendEmpty()
					updateResourceMap(lr.Resource().Attributes(), "2", "2", "2", "2")
					sl := lr.ScopeLogs().AppendEmpty()
					logRecord := sl.LogRecords().AppendEmpty()
					logRecord.Body().SetStr("Event-2")
					logRecord.SetTimestamp(pcommon.Timestamp(nanoseconds))
					logRecord.Attributes().PutStr("field", "value2")

					logRecord = sl.LogRecords().AppendEmpty()
					logRecord.Body().SetStr("Event-4")
					logRecord.SetTimestamp(pcommon.Timestamp(nanoseconds))
					logRecord.Attributes().PutStr("field", "value2")
				}
				{
					lr := logs.ResourceLogs().AppendEmpty()
					updateResourceMap(lr.Resource().Attributes(), "1", "2", "1", "2")
					sl := lr.ScopeLogs().AppendEmpty()
					logRecord := sl.LogRecords().AppendEmpty()
					logRecord.Body().SetStr("Event-5")
					logRecord.SetTimestamp(pcommon.Timestamp(nanoseconds))
					logRecord.Attributes().PutStr("field", "value1-2")
				}
				{
					lr := logs.ResourceLogs().AppendEmpty()
					updateResourceMap(lr.Resource().Attributes(), "2", "1", "2", "1")
					sl := lr.ScopeLogs().AppendEmpty()
					logRecord := sl.LogRecords().AppendEmpty()
					logRecord.Body().SetStr("Event-6")
					logRecord.SetTimestamp(pcommon.Timestamp(nanoseconds))
					logRecord.Attributes().PutStr("field", "value2-1")
				}

				return logs.ResourceLogs()
			}(),
			hecConfig: defaultTestingHecConfig,
			wantErr:   nil,
		},
	}
	n := len(tests)
	for _, tt := range tests[n-1:] {
		t.Run(tt.name, func(t *testing.T) {
			result, err := splunkHecToLogData(zap.NewNop(), tt.events, func(pcommon.Resource) {}, tt.hecConfig)
			assert.Equal(t, tt.wantErr, err)
			clearObservedTimestamps(result)
			require.Equal(t, tt.output.Len(), result.ResourceLogs().Len())
			for i := 0; i < result.ResourceLogs().Len(); i++ {
				assert.Equal(t, tt.output.At(i), result.ResourceLogs().At(i))
			}
		})
	}
}

func Test_SplunkHecRawToLogData(t *testing.T) {
	const (
		testTimestampVal = 1695146885
	)
	hecConfig := &Config{
		HecToOtelAttrs: translator.HecToOtelAttrs{
			Source:     "mysource",
			SourceType: "mysourcetype",
			Index:      "myindex",
			Host:       "myhost",
		},
	}
	tests := []struct {
		name           string
		sc             io.Reader
		query          map[string][]string
		assertResource func(t *testing.T, got plog.Logs, slLen int)
		config         *Config
		time           pcommon.Timestamp
	}{
		{
			name: "all_mapping",
			sc: func() io.Reader {
				reader := io.NopCloser(bytes.NewReader([]byte("test")))
				return reader
			}(),
			query: func() map[string][]string {
				m := make(map[string][]string)
				k := []string{"foo"}
				m[host] = k
				m[sourcetype] = k
				m[source] = k
				m[index] = k
				m[queryTime] = []string{"1695146885"}
				return m
			}(),
			assertResource: func(t *testing.T, got plog.Logs, slLen int) {
				assert.Equal(t, 1, slLen)
				attrs := got.ResourceLogs().At(0).Resource().Attributes()
				assert.Equal(t, 4, attrs.Len())
				if v, ok := attrs.Get("myhost"); ok {
					assert.Equal(t, "foo", v.AsString())
				} else {
					assert.Fail(t, "host is not added to attributes")
				}
				if v, ok := attrs.Get("mysourcetype"); ok {
					assert.Equal(t, "foo", v.AsString())
				} else {
					assert.Fail(t, "sourcetype is not added to attributes")
				}
				if v, ok := attrs.Get("mysource"); ok {
					assert.Equal(t, "foo", v.AsString())
				} else {
					assert.Fail(t, "source is not added to attributes")
				}
				if v, ok := attrs.Get("myindex"); ok {
					assert.Equal(t, "foo", v.AsString())
				} else {
					assert.Fail(t, "index is not added to attributes")
				}
				assert.Equal(t, time.Unix(testTimestampVal, 0).Unix(), got.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Timestamp().AsTime().Unix())
			},
			config: hecConfig,
			time:   pcommon.NewTimestampFromTime(time.Unix(testTimestampVal, 0)),
		},
		{
			name: "some_mapping",
			sc: func() io.Reader {
				reader := io.NopCloser(bytes.NewReader([]byte("test")))
				return reader
			}(),
			query: func() map[string][]string {
				m := make(map[string][]string)
				k := []string{"foo"}
				m[host] = k
				m[sourcetype] = k
				return m
			}(),
			assertResource: func(t *testing.T, got plog.Logs, slLen int) {
				assert.Equal(t, 1, slLen)
				attrs := got.ResourceLogs().At(0).Resource().Attributes()
				assert.Equal(t, 2, attrs.Len())
				if v, ok := attrs.Get("myhost"); ok {
					assert.Equal(t, "foo", v.AsString())
				} else {
					assert.Fail(t, "host is not added to attributes")
				}
				if v, ok := attrs.Get("mysourcetype"); ok {
					assert.Equal(t, "foo", v.AsString())
				} else {
					assert.Fail(t, "sourcetype is not added to attributes")
				}
				assert.Equal(t, time.Unix(0, 0).Unix(), got.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Timestamp().AsTime().Unix())
			},
			config: hecConfig,
		},
		{
			name: "no splitting",
			sc: func() io.Reader {
				reader := io.NopCloser(bytes.NewReader([]byte("test\nfoo\r\nbar")))
				return reader
			}(),
			query: func() map[string][]string {
				return map[string][]string{}
			}(),
			assertResource: func(t *testing.T, got plog.Logs, _ int) {
				assert.Equal(t, 1, got.LogRecordCount())
				assert.Equal(t, time.Unix(testTimestampVal, 0).Unix(), got.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Timestamp().AsTime().Unix())
			},
			config: func() *Config {
				return &Config{
					Splitting: SplittingStrategyNone,
				}
			}(),
			time: pcommon.NewTimestampFromTime(time.Unix(testTimestampVal, 0)),
		},
		{
			name: "line splitting",
			sc: func() io.Reader {
				reader := io.NopCloser(bytes.NewReader([]byte("test\nfoo\r\nbar")))
				return reader
			}(),
			query: func() map[string][]string {
				return map[string][]string{}
			}(),
			assertResource: func(t *testing.T, got plog.Logs, _ int) {
				assert.Equal(t, 3, got.LogRecordCount())
			},
			config: func() *Config {
				return &Config{}
			}(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, slLen, err := splunkHecRawToLogData(tt.sc, tt.query, func(_ pcommon.Resource) {}, tt.config, tt.time)
			require.NoError(t, err)
			tt.assertResource(t, result, slLen)
		})
	}
}

func Test_SplunkHecToLogData_SetsObservedTimestamp(t *testing.T) {
	events := []*translator.Event{
		{Time: 0, Host: "localhost", Source: "mysource", SourceType: "mysourcetype", Index: "myindex", Event: "value"},
	}
	before := pcommon.NewTimestampFromTime(time.Now())
	result, err := splunkHecToLogData(zap.NewNop(), events, func(pcommon.Resource) {}, defaultTestingHecConfig)
	after := pcommon.NewTimestampFromTime(time.Now())
	require.NoError(t, err)
	lr := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assert.GreaterOrEqual(t, lr.ObservedTimestamp(), before)
	assert.LessOrEqual(t, lr.ObservedTimestamp(), after)
}

func Test_SplunkHecRawToLogData_SetsObservedTimestamp(t *testing.T) {
	reader := io.NopCloser(bytes.NewReader([]byte("line1\nline2")))
	before := pcommon.NewTimestampFromTime(time.Now())
	result, slLen, err := splunkHecRawToLogData(reader, map[string][]string{}, func(pcommon.Resource) {}, &Config{}, 0)
	after := pcommon.NewTimestampFromTime(time.Now())
	require.NoError(t, err)
	require.Equal(t, 2, slLen)
	for i := range slLen {
		lr := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(i)
		assert.GreaterOrEqual(t, lr.ObservedTimestamp(), before)
		assert.LessOrEqual(t, lr.ObservedTimestamp(), after)
	}
}

type failingReader struct {
	data []byte
	read bool
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if !r.read {
		r.read = true
		n := copy(p, r.data)
		return n, nil
	}
	return 0, r.err
}

func Test_SplunkHecRawToLogData_LongLinesAndEdgeCases(t *testing.T) {
	longLine := strings.Repeat("a", 70000)

	tests := []struct {
		name string
		in   string
		want []string
	}{
		{
			name: "line_longer_than_64KiB",
			in:   "before\n" + longLine + "\nafter\n",
			want: []string{"before", longLine, "after"},
		},
		{
			name: "empty_input",
			in:   "",
			want: nil,
		},
		{
			name: "single_newline",
			in:   "\n",
			want: []string{""},
		},
		{
			name: "crlf_and_trailing_cr_at_eof",
			in:   "first\r\nsecond\r",
			want: []string{"first", "second\r"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, slLen, err := splunkHecRawToLogData(strings.NewReader(tt.in), map[string][]string{}, nil, &Config{Splitting: SplittingStrategyLine}, 0)
			require.NoError(t, err)
			require.Equal(t, len(tt.want), slLen)
			require.Equal(t, len(tt.want), result.LogRecordCount())
			for i, want := range tt.want {
				got := result.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(i).Body().AsString()
				assert.Equal(t, want, got)
			}
		})
	}
}

func Test_SplunkHecRawToLogData_ReadErrors(t *testing.T) {
	t.Run("mid_stream_reader_error", func(t *testing.T) {
		wantErr := errors.New("boom")
		r := &failingReader{data: []byte("first\n"), err: wantErr}
		_, slLen, err := splunkHecRawToLogData(r, map[string][]string{}, nil, &Config{Splitting: SplittingStrategyLine}, 0)
		require.ErrorIs(t, err, wantErr)
		assert.Equal(t, 0, slLen)
	})

	t.Run("line_exceeds_max_size_with_newline", func(t *testing.T) {
		in := strings.Repeat("x", maxRawLineSize+1) + "\nafter\n"
		_, slLen, err := splunkHecRawToLogData(strings.NewReader(in), map[string][]string{}, nil, &Config{Splitting: SplittingStrategyLine}, 0)
		require.ErrorIs(t, err, boundedio.ErrTooLarge)
		assert.Equal(t, 0, slLen)
	})

	t.Run("line_exceeds_max_size_at_eof", func(t *testing.T) {
		in := strings.Repeat("x", maxRawLineSize+1)
		_, slLen, err := splunkHecRawToLogData(strings.NewReader(in), map[string][]string{}, nil, &Config{Splitting: SplittingStrategyLine}, 0)
		require.ErrorIs(t, err, boundedio.ErrTooLarge)
		assert.Equal(t, 0, slLen)
	})
}

// clearObservedTimestamps zeroes the non-deterministic ObservedTimestamp so deep-equality against fixed expected logs holds.
func clearObservedTimestamps(logs plog.Logs) {
	rls := logs.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		sls := rls.At(i).ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			for k := 0; k < lrs.Len(); k++ {
				lrs.At(k).SetObservedTimestamp(0)
			}
		}
	}
}

func updateResourceMap(pmap pcommon.Map, host, source, sourcetype, index string) {
	pmap.PutStr("host.name", host)
	pmap.PutStr("com.splunk.source", source)
	pmap.PutStr("com.splunk.sourcetype", sourcetype)
	pmap.PutStr("com.splunk.index", index)
}

func createLogsSlice(nanoseconds int) plog.ResourceLogsSlice {
	lrs := plog.NewResourceLogsSlice()
	lr := lrs.AppendEmpty()
	updateResourceMap(lr.Resource().Attributes(), "localhost", "mysource", "mysourcetype", "myindex")
	sl := lr.ScopeLogs().AppendEmpty()
	logRecord := sl.LogRecords().AppendEmpty()
	logRecord.Body().SetStr("value")
	logRecord.SetTimestamp(pcommon.Timestamp(nanoseconds))
	logRecord.Attributes().PutStr("foo", "bar")

	return lrs
}

func TestConvertToValueEmpty(t *testing.T) {
	value := pcommon.NewValueEmpty()
	assert.NoError(t, convertToValue(zap.NewNop(), nil, value))
	assert.Equal(t, pcommon.NewValueEmpty(), value)
}

func TestConvertToValueString(t *testing.T) {
	value := pcommon.NewValueEmpty()
	assert.NoError(t, convertToValue(zap.NewNop(), "foo", value))
	assert.Equal(t, pcommon.NewValueStr("foo"), value)
}

func TestConvertToValueBool(t *testing.T) {
	value := pcommon.NewValueEmpty()
	assert.NoError(t, convertToValue(zap.NewNop(), false, value))
	assert.Equal(t, pcommon.NewValueBool(false), value)
}

func TestConvertToValueFloat(t *testing.T) {
	value := pcommon.NewValueEmpty()
	assert.NoError(t, convertToValue(zap.NewNop(), 12.3, value))
	assert.Equal(t, pcommon.NewValueDouble(12.3), value)
}

func TestConvertToValueMap(t *testing.T) {
	value := pcommon.NewValueEmpty()
	assert.NoError(t, convertToValue(zap.NewNop(), map[string]any{"foo": "bar"}, value))
	atts := pcommon.NewValueMap()
	attMap := atts.Map()
	attMap.PutStr("foo", "bar")
	assert.Equal(t, atts, value)
}

func TestConvertToValueArray(t *testing.T) {
	value := pcommon.NewValueEmpty()
	assert.NoError(t, convertToValue(zap.NewNop(), []any{"foo"}, value))
	arrValue := pcommon.NewValueSlice()
	arr := arrValue.Slice()
	arr.AppendEmpty().SetStr("foo")
	assert.Equal(t, arrValue, value)
}

func TestConvertToValueInvalid(t *testing.T) {
	assert.Error(t, convertToValue(zap.NewNop(), translator.Event{}, pcommon.NewValueEmpty()))
}

func TestConvertToValueInvalidInMap(t *testing.T) {
	assert.Error(t, convertToValue(zap.NewNop(), map[string]any{"foo": translator.Event{}}, pcommon.NewValueEmpty()))
}

func TestConvertToValueInvalidInArray(t *testing.T) {
	assert.Error(t, convertToValue(zap.NewNop(), []any{translator.Event{}}, pcommon.NewValueEmpty()))
}
