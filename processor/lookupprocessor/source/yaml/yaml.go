// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package yaml provides a YAML file-based lookup source.
package yaml // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/source/yaml"

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/lookupsource"
)

const sourceType = "yaml"

// Config is the configuration for the YAML lookup source. The file should
// contain a flat map of string keys to values.
type Config struct {
	lookupsource.FileSourceConfig `mapstructure:",squash"`
}

// Validate implements lookupsource.SourceConfig.
func (c *Config) Validate() error {
	return c.FileSourceConfig.Validate()
}

// NewFactory creates a factory for the YAML source.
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

// parse decodes the top-level mapping one entry at a time. Decoding the whole
// document into a map makes the YAML library compare every pair of keys to
// detect duplicates, which is quadratic and takes tens of seconds for a
// table with 100k entries. Duplicates are detected here with a map instead.
func parse(content []byte) (map[string]any, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}

	root := doc.Content[0]
	if root.Kind != yaml.MappingNode || hasMergeKey(root) {
		// Let the library handle documents that are not a plain mapping.
		var data map[string]any
		if err := doc.Decode(&data); err != nil {
			return nil, err
		}
		return data, nil
	}

	data := make(map[string]any, len(root.Content)/2)
	keyLines := make(map[string]int, len(root.Content)/2)
	var duplicates strings.Builder
	for i := 0; i+1 < len(root.Content); i += 2 {
		keyNode, valueNode := root.Content[i], root.Content[i+1]

		var key string
		if err := keyNode.Decode(&key); err != nil {
			return nil, err
		}
		if line, ok := keyLines[key]; ok {
			fmt.Fprintf(&duplicates, "\n   line %d: mapping key %q already defined at line %d", keyNode.Line, key, line)
			continue
		}
		keyLines[key] = keyNode.Line

		// The load fails once a duplicate is found, so skip decoding the rest.
		if duplicates.Len() > 0 {
			continue
		}
		var value any
		if err := valueNode.Decode(&value); err != nil {
			return nil, err
		}
		data[key] = value
	}
	if duplicates.Len() > 0 {
		return nil, errors.New("duplicate lookup entries:" + duplicates.String())
	}
	return data, nil
}

// hasMergeKey reports whether the mapping has a merge key. The parser tags an
// unquoted << as !!merge, while a quoted or !!str-tagged << is a plain key.
func hasMergeKey(n *yaml.Node) bool {
	for i := 0; i < len(n.Content); i += 2 {
		if k := n.Content[i]; k.Kind == yaml.ScalarNode && k.ShortTag() == "!!merge" {
			return true
		}
	}
	return false
}

func createSource(
	_ context.Context,
	settings lookupsource.CreateSettings,
	cfg lookupsource.SourceConfig,
) (lookupsource.Source, error) {
	yamlCfg := cfg.(*Config)

	reloadMetrics, err := lookupsource.NewReloadMetrics(settings.TelemetrySettings, metadata.ScopeName)
	if err != nil {
		return nil, err
	}

	fl := lookupsource.NewFileLookup(lookupsource.FileLookupSettings{
		Path:           yamlCfg.Path,
		ReloadInterval: yamlCfg.ReloadInterval,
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
