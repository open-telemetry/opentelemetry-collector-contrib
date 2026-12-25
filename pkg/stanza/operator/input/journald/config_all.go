// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package journald // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/input/journald"

import (
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
)

const operatorType = "journald_input"

// NewConfig creates a new input config with default values
func NewConfig() *Config {
	return NewConfigWithID(operatorType)
}

// NewConfigWithID creates a new input config with default values
func NewConfigWithID(operatorID string) *Config {
	return &Config{
		InputConfig:    helper.NewInputConfig(operatorID, operatorType),
		StartAt:        "end",
		Priority:       "info",
		JournalctlPath: "journalctl",
	}
}

// Config is the configuration of a journald input operator
type Config struct {
	helper.InputConfig `mapstructure:",squash"`

	RootPath                     string        `mapstructure:"root_path,omitempty"`
	JournalctlPath               string        `mapstructure:"journalctl_path,omitempty"`
	Directory                    *string       `mapstructure:"directory,omitempty"`
	Files                        []string      `mapstructure:"files,omitempty"`
	StartAt                      string        `mapstructure:"start_at,omitempty"`
	Units                        []string      `mapstructure:"units,omitempty"`
	Priority                     string        `mapstructure:"priority,omitempty"`
	Matches                      []MatchConfig `mapstructure:"matches,omitempty"`
	Identifiers                  []string      `mapstructure:"identifiers,omitempty"`
	Grep                         string        `mapstructure:"grep,omitempty"`
	Dmesg                        bool          `mapstructure:"dmesg,omitempty"`
	All                          bool          `mapstructure:"all,omitempty"`
	Namespace                    string        `mapstructure:"namespace,omitempty"`
	ConvertMessageBytes          bool          `mapstructure:"convert_message_bytes,omitempty"`
	Merge                        bool          `mapstructure:"merge,omitempty"`
	IncludeLogRecordOriginal     bool          `mapstructure:"include_log_record_original,omitempty"`
	ConvertToSemanticConventions bool          `mapstructure:"convert_to_semantic_conventions,omitempty"`

	// ExportParser makes the operator read the journal using the
	// journal export format instead of JSON. It is meant for development and
	// testing and will be removed once the JSON parser has been replaced.
	ExportParser bool `mapstructure:"export_parser,omitempty"`
}

type MatchConfig map[string]string
