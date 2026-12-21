// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0
package syslog

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/operatortest"
)

func TestUnmarshal(t *testing.T) {
	operatortest.ConfigUnmarshalTests{
		DefaultConfig: NewConfig(),
		TestsFile:     filepath.Join(".", "testdata", "config.yaml"),
		Tests: []operatortest.ConfigUnmarshalTest{
			{
				Name:               "default",
				Expect:             NewConfig(),
				ExpectUnmarshalErr: false, // missing protocol, caught later by Config.Validate()
			},
			{
				Name: "rfc3164",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC3164
					return cfg
				}(),
			},
			{
				Name: "rfc5424",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					return cfg
				}(),
			},
			{
				Name: "none",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = None
					return cfg
				}(),
			},
			{
				Name: "location",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					cfg.Location = "FOO"
					return cfg
				}(),
			},
			{
				Name: "on_error_drop",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					cfg.OnError = "drop"
					return cfg
				}(),
			},
			{
				Name: "parse_from_simple",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					cfg.ParseFrom = entry.NewBodyField("from")
					return cfg
				}(),
			},
			{
				Name: "parse_to_simple",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					cfg.ParseTo = entry.RootableField{Field: entry.NewBodyField("log")}
					return cfg
				}(),
			},
			{
				Name: "timestamp",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					parseField := entry.NewBodyField("timestamp_field")
					newTime := helper.TimeParser{
						LayoutType: "strptime",
						Layout:     "%Y-%m-%d",
						ParseFrom:  &parseField,
					}
					cfg.TimeParser = &newTime
					return cfg
				}(),
			},
			{
				Name: "severity",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					parseField := entry.NewBodyField("severity_field")
					severityParser := helper.NewSeverityConfig()
					severityParser.ParseFrom = &parseField
					mapping := map[string]any{
						"critical": "5xx",
						"error":    "4xx",
						"info":     "3xx",
						"debug":    "2xx",
					}
					severityParser.Mapping = mapping
					cfg.SeverityConfig = &severityParser
					return cfg
				}(),
			},
			{
				Name: "scope_name",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					loggerNameParser := helper.NewScopeNameParser()
					loggerNameParser.ParseFrom = entry.NewBodyField("logger_name_field")
					cfg.ScopeNameParser = &loggerNameParser
					return cfg
				}(),
			},
			{
				Name: "rfc3164_timestamp_options",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC3164
					cfg.AllowRFC3339Timestamp = true
					cfg.AllowSecondFractions = true
					return cfg
				}(),
			},
			{
				Name: "rfc5424_compliant_msg",
				Expect: func() *Config {
					cfg := NewConfig()
					cfg.Protocol = RFC5424
					cfg.CompliantMsg = true
					return cfg
				}(),
			},
		},
	}.Run(t)
}

func TestRFC5424CompliantMsg(t *testing.T) {
	trailer := LFTrailer
	testCases := []struct {
		desc        string
		base        BaseConfig
		errContents string
	}{
		{
			desc: "RFC5424",
			base: BaseConfig{Protocol: RFC5424, CompliantMsg: true},
		},
		{
			desc: "RFC5424 with octet counting",
			base: BaseConfig{Protocol: RFC5424, CompliantMsg: true, EnableOctetCounting: true},
		},
		{
			desc: "RFC5424 with non-transparent framing",
			base: BaseConfig{Protocol: RFC5424, CompliantMsg: true, NonTransparentFramingTrailer: &trailer},
		},
		{
			desc:        "RFC3164",
			base:        BaseConfig{Protocol: RFC3164, CompliantMsg: true},
			errContents: "compliant_msg is only compatible with protocol rfc5424",
		},
		{
			desc:        "none",
			base:        BaseConfig{Protocol: None, CompliantMsg: true},
			errContents: "compliant_msg is only compatible with protocol rfc5424",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			cfg := &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig:   tc.base,
			}
			_, err := cfg.Build(componenttest.NewNopTelemetrySettings())
			if tc.errContents != "" {
				require.ErrorContains(t, err, tc.errContents)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestRFC3164TimestampOptions(t *testing.T) {
	testCases := []struct {
		desc        string
		base        BaseConfig
		errContents string
	}{
		{
			desc: "RFC3339 timestamp with RFC3164",
			base: BaseConfig{Protocol: RFC3164, AllowRFC3339Timestamp: true},
		},
		{
			desc: "Second fractions with RFC3164 and octet counting",
			base: BaseConfig{Protocol: RFC3164, AllowSecondFractions: true, EnableOctetCounting: true},
		},
		{
			desc:        "RFC3339 timestamp with RFC5424",
			base:        BaseConfig{Protocol: RFC5424, AllowRFC3339Timestamp: true},
			errContents: "allow_rfc3339_timestamp is only compatible with protocol rfc3164",
		},
		{
			desc:        "Second fractions with none",
			base:        BaseConfig{Protocol: None, AllowSecondFractions: true},
			errContents: "allow_second_fractions is only compatible with protocol rfc3164",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			cfg := &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig:   tc.base,
			}
			_, err := cfg.Build(componenttest.NewNopTelemetrySettings())
			if tc.errContents != "" {
				require.ErrorContains(t, err, tc.errContents)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestParserMissingProtocol(t *testing.T) {
	set := componenttest.NewNopTelemetrySettings()
	_, err := NewConfig().Build(set)
	require.ErrorContains(t, err, "missing field 'protocol'")
}

func TestRFC6587ConfigOptions(t *testing.T) {
	validFramingTrailer := NULTrailer
	invalidFramingTrailer := "bad"
	testCases := []struct {
		desc        string
		cfg         *Config
		errContents string
	}{
		{
			desc: "Valid Octet Counting with RFC3164",
			cfg: &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig: BaseConfig{
					Protocol:            RFC3164,
					EnableOctetCounting: true,
				},
			},
			errContents: "",
		},
		{
			desc: "Non-Transparent-Framing with RFC3164",
			cfg: &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig: BaseConfig{
					Protocol:                     RFC3164,
					NonTransparentFramingTrailer: &validFramingTrailer,
				},
			},
			errContents: "non_transparent_framing is only compatible with protocol rfc5424",
		},
		{
			desc: "Non-Transparent-Framing and Octet counting both enabled with RFC5424",
			cfg: &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig: BaseConfig{
					Protocol:                     RFC5424,
					NonTransparentFramingTrailer: &validFramingTrailer,
					EnableOctetCounting:          true,
				},
			},
			errContents: "only one of octet_counting or non_transparent_framing can be enabled",
		},
		{
			desc: "Valid Octet Counting",
			cfg: &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig: BaseConfig{
					Protocol:                     RFC5424,
					NonTransparentFramingTrailer: nil,
					EnableOctetCounting:          true,
				},
			},
			errContents: "",
		},
		{
			desc: "Valid Non-Transparent-Framing Trailer",
			cfg: &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig: BaseConfig{
					Protocol:                     RFC5424,
					NonTransparentFramingTrailer: &validFramingTrailer,
					EnableOctetCounting:          false,
				},
			},
			errContents: "",
		},
		{
			desc: "Invalid Non-Transparent-Framing Trailer",
			cfg: &Config{
				ParserConfig: helper.NewParserConfig(operatorType, operatorType),
				BaseConfig: BaseConfig{
					Protocol:                     RFC5424,
					NonTransparentFramingTrailer: &invalidFramingTrailer,
					EnableOctetCounting:          false,
				},
			},
			errContents: "invalid non_transparent_framing_trailer",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			set := componenttest.NewNopTelemetrySettings()
			_, err := tc.cfg.Build(set)
			if tc.errContents != "" {
				require.ErrorContains(t, err, tc.errContents)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestParserInvalidLocation(t *testing.T) {
	config := NewConfig()
	config.Location = "not_a_location"
	config.Protocol = RFC3164

	set := componenttest.NewNopTelemetrySettings()
	_, err := config.Build(set)
	require.ErrorContains(t, err, "failed to load location "+config.Location)
}
