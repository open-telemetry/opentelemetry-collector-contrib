// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package json provides a JSON file-based lookup source.
package json // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/json"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

const sourceType = "json"

// Config is the configuration for the JSON lookup source. The file should
// contain a JSON object mapping string keys to values.
type Config struct {
	lookupsource.FileSourceConfig `mapstructure:",squash"`
}

// Validate implements lookupsource.SourceConfig.
func (c *Config) Validate() error {
	return c.FileSourceConfig.Validate()
}

// NewFactory creates a factory for the JSON source.
func NewFactory() lookupsource.SourceFactory {
	return lookupsource.NewSourceFactory(
		sourceType,
		createDefaultConfig,
		createSource,
	)
}

func createDefaultConfig() lookupsource.SourceConfig {
	return &Config{}
}

// parse decodes a top-level JSON object. Numbers are decoded as json.Number
// and converted to int64 when integral and in range, else float64, so lookup
// results keep their type when written as attributes.
func parse(content []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(content))
	dec.UseNumber()

	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		return nil, err
	}
	if data == nil {
		return nil, errors.New("top level must be a JSON object, got null")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after top-level JSON object")
	}

	for k, v := range data {
		converted, err := convertNumbers(v)
		if err != nil {
			return nil, err
		}
		data[k] = converted
	}
	return data, nil
}

func convertNumbers(v any) (any, error) {
	switch val := v.(type) {
	case json.Number:
		if i, err := val.Int64(); err == nil {
			return i, nil
		}
		f, err := val.Float64()
		if err == nil {
			return f, nil
		}
		return nil, err
	case map[string]any:
		for k, elem := range val {
			converted, err := convertNumbers(elem)
			if err != nil {
				return nil, err
			}
			val[k] = converted
		}
	case []any:
		for i, elem := range val {
			converted, err := convertNumbers(elem)
			if err != nil {
				return nil, err
			}
			val[i] = converted
		}
	}
	return v, nil
}

func createSource(
	_ context.Context,
	settings lookupsource.CreateSettings,
	cfg lookupsource.SourceConfig,
) (lookupsource.Source, error) {
	jsonCfg := cfg.(*Config)

	reloadMetrics, err := lookupsource.NewReloadMetrics(settings.TelemetrySettings, metadata.ScopeName)
	if err != nil {
		return nil, err
	}

	fl := lookupsource.NewFileLookup(lookupsource.FileLookupSettings{
		Path:           jsonCfg.Path,
		ReloadInterval: jsonCfg.ReloadInterval,
		Parse:          parse,
		Logger:         settings.TelemetrySettings.Logger,
		OnReload:       reloadMetrics.Record,
	})

	return lookupsource.NewSource(
		fl.Lookup,
		func() string { return sourceType },
		fl.Start,
		fl.Shutdown,
	), nil
}
