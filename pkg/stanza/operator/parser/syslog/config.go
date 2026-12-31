// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package syslog // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/parser/syslog"

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
)

const (
	operatorType = "syslog_parser"

	RFC3164 = "rfc3164"
	RFC5424 = "rfc5424"
	None    = "none"

	NULTrailer = "NUL"
	LFTrailer  = "LF"
)

func init() {
	operator.Register(operatorType, func() operator.Builder { return NewConfig() })
}

// NewConfig creates a new syslog parser config with default values
func NewConfig() *Config {
	return NewConfigWithID(operatorType)
}

// NewConfigWithID creates a new syslog parser config with default values
func NewConfigWithID(operatorID string) *Config {
	return &Config{
		ParserConfig: helper.NewParserConfig(operatorID, operatorType),
	}
}

// Config is the configuration of a syslog parser operator.
type Config struct {
	helper.ParserConfig `mapstructure:",squash"`
	BaseConfig          `mapstructure:",squash"`
}

// BaseConfig is the detailed configuration of a syslog parser.
type BaseConfig struct {
	Protocol                     string  `mapstructure:"protocol,omitempty"`
	Location                     string  `mapstructure:"location,omitempty"`
	EnableOctetCounting          bool    `mapstructure:"enable_octet_counting,omitempty"`
	AllowSkipPriHeader           bool    `mapstructure:"allow_skip_pri_header,omitempty"`
	AllowRFC3339Timestamp        bool    `mapstructure:"allow_rfc3339_timestamp,omitempty"`
	AllowSecondFractions         bool    `mapstructure:"allow_second_fractions,omitempty"`
	NonTransparentFramingTrailer *string `mapstructure:"non_transparent_framing_trailer,omitempty"`
	MaxOctets                    int     `mapstructure:"max_octets,omitempty"`
	CompliantMsg                 bool    `mapstructure:"compliant_msg,omitempty"`
}

// Build will build a JSON parser operator.
func (c Config) Build(set component.TelemetrySettings) (operator.Operator, error) {
	proto := strings.ToLower(c.Protocol)

	// For RFC protocols, set up the default time parser if not provided.
	// For 'none' protocol, skip automatic time parser setup since timestamp may not exist.
	if c.TimeParser == nil && proto != None {
		parseFromField := entry.NewAttributeField("timestamp")
		c.TimeParser = &helper.TimeParser{
			ParseFrom:  &parseFromField,
			LayoutType: helper.NativeKey,
		}
	}

	parserOperator, err := c.ParserConfig.Build(set)
	if err != nil {
		return nil, err
	}

	switch {
	case proto == "":
		return nil, errors.New("missing field 'protocol'")
	case proto != RFC5424 && proto != RFC3164 && proto != None:
		return nil, fmt.Errorf("unsupported protocol version: %s", proto)
	case c.NonTransparentFramingTrailer != nil && c.EnableOctetCounting:
		return nil, errors.New("only one of octet_counting or non_transparent_framing can be enabled")
	case proto == None && c.NonTransparentFramingTrailer != nil:
		return nil, errors.New("non_transparent_framing is not compatible with protocol none")
	case proto != RFC5424 && c.NonTransparentFramingTrailer != nil:
		return nil, errors.New("non_transparent_framing is only compatible with protocol rfc5424")
	case proto != RFC3164 && c.AllowRFC3339Timestamp:
		return nil, errors.New("allow_rfc3339_timestamp is only compatible with protocol rfc3164")
	case proto != RFC3164 && c.AllowSecondFractions:
		return nil, errors.New("allow_second_fractions is only compatible with protocol rfc3164")
	case proto != RFC5424 && c.CompliantMsg:
		return nil, errors.New("compliant_msg is only compatible with protocol rfc5424")
	case c.NonTransparentFramingTrailer != nil:
		if *c.NonTransparentFramingTrailer != NULTrailer && *c.NonTransparentFramingTrailer != LFTrailer {
			return nil, fmt.Errorf("invalid non_transparent_framing_trailer '%s'. Must be either 'LF' or 'NUL'", *c.NonTransparentFramingTrailer)
		}
	}

	if c.Location == "" {
		c.Location = "UTC"
	}

	location, err := time.LoadLocation(c.Location)
	if err != nil {
		return nil, fmt.Errorf("failed to load location %s: %w", c.Location, err)
	}

	return &Parser{
		ParserOperator:               parserOperator,
		protocol:                     proto,
		location:                     location,
		enableOctetCounting:          c.EnableOctetCounting,
		allowSkipPriHeader:           c.AllowSkipPriHeader,
		allowRFC3339Timestamp:        c.AllowRFC3339Timestamp,
		allowSecondFractions:         c.AllowSecondFractions,
		nonTransparentFramingTrailer: c.NonTransparentFramingTrailer,
		maxOctets:                    c.MaxOctets,
		compliantMsg:                 c.CompliantMsg,
	}, nil
}
