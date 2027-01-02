// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package textencodingextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/textencodingextension"
import (
	"errors"
	"regexp"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/textutils"
)

type Config struct {
	Encoding              string `mapstructure:"encoding"`
	MarshalingSeparator   string `mapstructure:"marshaling_separator"`
	UnmarshalingSeparator string `mapstructure:"unmarshaling_separator"`
	UnmarshalingRegex     string `mapstructure:"unmarshaling_regex"`
	FieldSeparator        string `mapstructure:"field_separator"`
	KeyValueSeparator     string `mapstructure:"key_value_separator"`
	// prevent unkeyed literal initialization
	_ struct{}
}

func (c *Config) Validate() error {
	if c.UnmarshalingSeparator != "" {
		if _, err := regexp.Compile(c.UnmarshalingSeparator); err != nil {
			return err
		}
	}
	hasKV := c.FieldSeparator != "" || c.KeyValueSeparator != ""
	if hasKV && (c.FieldSeparator == "" || c.KeyValueSeparator == "") {
		return errors.New("field_separator and key_value_separator must both be set")
	}
	if c.UnmarshalingRegex != "" && hasKV {
		return errors.New("unmarshaling_regex cannot be combined with field_separator/key_value_separator")
	}
	if c.UnmarshalingRegex != "" {
		re, err := regexp.Compile(c.UnmarshalingRegex)
		if err != nil {
			return err
		}
		hasNamedGroup := false
		for _, name := range re.SubexpNames() {
			if name != "" {
				hasNamedGroup = true
				break
			}
		}
		if !hasNamedGroup {
			return errors.New("unmarshaling_regex must define at least one named capture group")
		}
	}
	_, err := textutils.LookupEncoding(c.Encoding)
	if err != nil {
		return err
	}
	return nil
}
