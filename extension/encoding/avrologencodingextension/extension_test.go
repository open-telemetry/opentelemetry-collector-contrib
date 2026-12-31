// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package avrologencodingextension

import (
	"fmt"
	"testing"

	"github.com/linkedin/goavro/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
)

func TestExtension_Start_Shutdown(t *testing.T) {
	avroExtension := &avroLogExtension{}

	err := avroExtension.Start(t.Context(), componenttest.NewNopHost())
	require.NoError(t, err)

	err = avroExtension.Shutdown(t.Context())
	require.NoError(t, err)
}

func TestUnmarshal(t *testing.T) {
	t.Parallel()

	schema, data := createAVROTestData(t)

	e, err := newExtension(&Config{Schema: schema})
	assert.NoError(t, err)

	logs, err := e.UnmarshalLogs(data)
	logRecord := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)

	assert.NoError(t, err)
	assert.JSONEq(t, "{\"count\":5,\"hostname\":\"host1\",\"level\":\"warn\",\"levelEnum\":\"INFO\",\"mapField\":{},\"message\":\"log message\",\"nestedRecord\":{\"field1\":12,\"field2\":\"val2\"},\"properties\":[\"prop1\",\"prop2\"],\"severity\":1,\"timestamp\":1697187201488000000}", logRecord.Body().AsString())
}

func TestInvalidUnmarshal(t *testing.T) {
	t.Parallel()

	schema, err := loadAVROSchemaFromFile("testdata/schema1.avro")

	require.NoError(t, err, "Failed to read avro schema file")

	e, err := newExtension(&Config{Schema: string(schema)})
	assert.NoError(t, err)

	_, err = e.UnmarshalLogs([]byte("NOT A AVRO"))
	assert.Error(t, err)
}

func TestUnmarshalNonRecord(t *testing.T) {
	t.Parallel()

	nullableRecord := `["null", {"type": "record", "name": "log", "fields": [{"name": "message", "type": "string"}]}]`
	tests := []struct {
		name    string
		schema  string
		data    string
		wantErr string
	}{
		{name: "null in union", schema: nullableRecord, data: `null`, wantErr: "got <nil>"},
		{name: "record in union", schema: nullableRecord, data: `{"log": {"message": "hello"}}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			codec, err := goavro.NewCodec(tt.schema)
			require.NoError(t, err)
			e, err := newExtension(&Config{Schema: tt.schema})
			require.NoError(t, err)

			logs, err := e.UnmarshalLogs(encodeAVROLogTestData(codec, tt.data))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Zero(t, logs.LogRecordCount())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 1, logs.LogRecordCount())
		})
	}
}

func TestNewExtensionRejectsNonRecordSchema(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		schema  string
		wantErr bool
	}{
		{name: "string", schema: `"string"`, wantErr: true},
		{name: "array", schema: `{"type": "array", "items": "string"}`, wantErr: true},
		{name: "union without a record", schema: `["null", "string"]`, wantErr: true},
		{name: "map", schema: `{"type": "map", "values": "string"}`},
		{name: "union with a record", schema: `["null", {"type": "record", "name": "log", "fields": [{"name": "message", "type": "string"}]}]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := newExtension(&Config{Schema: tt.schema})
			if tt.wantErr {
				require.ErrorContains(t, err, "must be a record or map")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestUnmarshalTimeLogicalTypes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		avroType string
		logical  string
		wantNs   int64
	}{
		{
			name:     "time-millis",
			avroType: "int",
			logical:  "time-millis",
			wantNs:   1_000_000,
		},
		{
			name:     "time-micros",
			avroType: "long",
			logical:  "time-micros",
			wantNs:   1_000,
		},
		{
			name:     "timestamp-millis",
			avroType: "long",
			logical:  "timestamp-millis",
			wantNs:   1_000_000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			schema := fmt.Sprintf(
				`{"type":"record","name":"Log","fields":[{"name":"at","type":{"type":%q,"logicalType":%q}}]}`,
				tt.avroType, tt.logical,
			)
			e, err := newExtension(&Config{Schema: schema})
			require.NoError(t, err)

			// Avro zigzag-encoded int/long value 1.
			logs, err := e.UnmarshalLogs([]byte{0x02})
			require.NoError(t, err)
			require.Equal(t, 1, logs.LogRecordCount())

			body := logs.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Map()
			val, ok := body.Get("at")
			require.True(t, ok)
			assert.Equal(t, tt.wantNs, val.Int())
		})
	}
}
