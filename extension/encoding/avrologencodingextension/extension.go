// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package avrologencodingextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/avrologencodingextension"

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding"
)

var _ encoding.LogsUnmarshalerExtension = (*avroLogExtension)(nil)

type avroLogExtension struct {
	deserializer avroDeserializer
}

func newExtension(config *Config) (*avroLogExtension, error) {
	deserializer, err := newAVROStaticSchemaDeserializer(config.Schema)
	if err != nil {
		return nil, err
	}

	return &avroLogExtension{deserializer: deserializer}, nil
}

func (e *avroLogExtension) UnmarshalLogs(buf []byte) (plog.Logs, error) {
	p := plog.NewLogs()

	avroLog, err := e.deserializer.Deserialize(buf)
	if err != nil {
		return p, fmt.Errorf("failed to deserialize avro log: %w", err)
	}

	logRecords := p.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	logRecords.SetObservedTimestamp(pcommon.NewTimestampFromTime(time.Now()))

	// Convert time.Time and time.Duration values as FromRaw does not support them
	replaceLogicalTypes(avroLog)

	// Set the unmarshaled avro as the body of the log record
	if err := logRecords.Body().SetEmptyMap().FromRaw(avroLog); err != nil {
		return p, err
	}

	return p, nil
}

func replaceLogicalTypes(m map[string]any) {
	for k, v := range m {
		m[k] = transformValue(v)
	}
}

func transformValue(value any) any {
	switch v := value.(type) {
	case time.Time:
		return v.UnixNano()
	case time.Duration:
		return v.Nanoseconds()
	case map[string]any:
		replaceLogicalTypes(v)
		return v
	case []any:
		for i, item := range v {
			v[i] = transformValue(item)
		}
		return v
	default:
		return value
	}
}

func (*avroLogExtension) Start(context.Context, component.Host) error {
	return nil
}

func (*avroLogExtension) Shutdown(context.Context) error {
	return nil
}
