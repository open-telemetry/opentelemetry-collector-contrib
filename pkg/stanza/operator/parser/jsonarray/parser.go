// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0
package jsonarray // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/parser/jsonarray"

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/valyala/fastjson"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
)

// Parser is an operator that parses json array in an entry.
type Parser struct {
	helper.ParserOperator
	parse parseFunc
}

type parseFunc func(any) (any, error)

var errUnsupportedType = errors.New("failed to parse entry")

func (p *Parser) ProcessBatch(ctx context.Context, entries []*entry.Entry) error {
	return p.ProcessBatchWith(ctx, entries, p.parse)
}

// Process will parse an entry for json array.
func (p *Parser) Process(ctx context.Context, e *entry.Entry) error {
	return p.ProcessWith(ctx, e, p.parse)
}

func generateParseToArrayFunc(pool *fastjson.ParserPool) parseFunc {
	return func(value any) (any, error) {
		jArrayLine, err := valueAsString(value)
		if err != nil {
			return nil, err
		}

		p := pool.Get()
		defer pool.Put(p)
		v, err := p.Parse(jArrayLine)
		if err != nil {
			return nil, errors.New("failed to parse entry")
		}

		jArray := v.GetArray() // a is a []*Value slice
		parsedValues := make([]any, len(jArray))
		for i := range jArray {
			parsedValues[i], err = convertValue(jArray[i])
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", i, err)
			}
		}

		return parsedValues, nil
	}
}

func generateParseToMapFunc(pool *fastjson.ParserPool, header []string) parseFunc {
	return func(value any) (any, error) {
		jArrayLine, err := valueAsString(value)
		if err != nil {
			return nil, err
		}

		p := pool.Get()
		defer pool.Put(p)
		v, err := p.Parse(jArrayLine)
		if err != nil {
			return nil, errors.New("failed to parse entry")
		}

		jArray := v.GetArray() // a is a []*Value slice
		if len(header) != len(jArray) {
			return nil, fmt.Errorf("wrong number of fields: expected %d, found %d", len(header), len(jArray))
		}
		parsedValues := make(map[string]any, len(jArray))
		for i := range jArray {
			parsedValue, err := convertValue(jArray[i])
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", header[i], err)
			}
			parsedValues[header[i]] = parsedValue
		}

		return parsedValues, nil
	}
}

// convertValue converts a single JSON array element to the value stored in the entry.
func convertValue(v *fastjson.Value) (any, error) {
	switch v.Type() {
	case fastjson.TypeNumber:
		return convertNumber(v)
	case fastjson.TypeString:
		return string(v.GetStringBytes()), nil
	case fastjson.TypeTrue:
		return true, nil
	case fastjson.TypeFalse:
		return false, nil
	case fastjson.TypeNull:
		return nil, nil
	case fastjson.TypeObject, fastjson.TypeArray:
		// Nested objects and arrays are kept as their JSON string since this parser doesn't support nested headers
		return v.String(), nil
	default:
		return nil, errUnsupportedType
	}
}

// convertNumber keeps integers that fit in an int64 as int64 and converts every other number to float64,
// the same as the json_parser operator. Numbers that are out of the float64 range, NaN and Inf fail the parse.
func convertNumber(v *fastjson.Value) (any, error) {
	if i64, err := v.Int64(); err == nil {
		return i64, nil
	}
	f64, err := v.Float64()
	if err != nil {
		return nil, fmt.Errorf("invalid number %s: %w", v, err)
	}
	if math.IsInf(f64, 0) || math.IsNaN(f64) {
		return nil, fmt.Errorf("number %s is out of range", v)
	}
	return f64, nil
}

// valueAsString interprets the given value as a string.
func valueAsString(value any) (string, error) {
	var s string
	switch t := value.(type) {
	case string:
		s += t
	case []byte:
		s += string(t)
	default:
		return s, fmt.Errorf("type '%T' cannot be parsed as json array", value)
	}

	return s, nil
}
