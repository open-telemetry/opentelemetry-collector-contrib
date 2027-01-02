// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package avrologencodingextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/avrologencodingextension"

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/linkedin/goavro/v2"
)

type avroDeserializer interface {
	Deserialize([]byte) (map[string]any, error)
}

type avroStaticSchemaDeserializer struct {
	codec *goavro.Codec
}

func newAVROStaticSchemaDeserializer(schema string) (avroDeserializer, error) {
	codec, err := goavro.NewCodec(schema)
	if err != nil {
		return nil, fmt.Errorf("failed to create avro codec: %w", err)
	}

	var canonical any
	if err := json.Unmarshal([]byte(codec.CanonicalSchema()), &canonical); err != nil {
		return nil, fmt.Errorf("failed to read avro schema: %w", err)
	}
	if !decodesToMap(canonical) {
		return nil, errors.New("avro schema must be a record or map, or a union that contains one")
	}

	return &avroStaticSchemaDeserializer{
		codec: codec,
	}, nil
}

func (d *avroStaticSchemaDeserializer) Deserialize(data []byte) (map[string]any, error) {
	native, _, err := d.codec.NativeFromBinary(data)
	if err != nil {
		return nil, fmt.Errorf("failed to deserialize avro record: %w", err)
	}

	record, ok := native.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected avro data to decode to a record or map, got %T", native)
	}

	return record, nil
}

// decodesToMap reports whether data with this canonical schema can decode to a map.
func decodesToMap(schema any) bool {
	switch s := schema.(type) {
	case map[string]any:
		return s["type"] == "record" || s["type"] == "map"
	case []any:
		return slices.ContainsFunc(s, decodesToMap)
	}
	return false
}
