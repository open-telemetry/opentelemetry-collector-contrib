// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0
package csv

import (
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/testutil"
)

var testHeader = "name,sev,msg"

func newTestParser(t *testing.T) *Parser {
	cfg := NewConfigWithID("test")
	cfg.Header = testHeader
	set := componenttest.NewNopTelemetrySettings()
	op, err := cfg.Build(set)
	require.NoError(t, err)
	return op.(*Parser)
}

func newTestParserIgnoreQuotes(t *testing.T) *Parser {
	cfg := NewConfigWithID("test")
	cfg.Header = testHeader
	cfg.IgnoreQuotes = true
	set := componenttest.NewNopTelemetrySettings()
	op, err := cfg.Build(set)
	require.NoError(t, err)
	return op.(*Parser)
}

func TestParserBuildFailure(t *testing.T) {
	cfg := NewConfigWithID("test")
	cfg.OnError = "invalid_on_error"
	set := componenttest.NewNopTelemetrySettings()
	_, err := cfg.Build(set)
	require.ErrorContains(t, err, "invalid `on_error` field")
}

func TestParserBuildFailureLazyIgnoreQuotes(t *testing.T) {
	cfg := NewConfigWithID("test")
	cfg.Header = testHeader
	cfg.LazyQuotes = true
	cfg.IgnoreQuotes = true
	set := componenttest.NewNopTelemetrySettings()
	_, err := cfg.Build(set)
	require.Error(t, err)
	require.ErrorContains(t, err, "only one of 'ignore_quotes' or 'lazy_quotes' can be true")
}

func TestParserBuildFailureInvalidDelimiter(t *testing.T) {
	cfg := NewConfigWithID("test")
	cfg.Header = testHeader
	cfg.FieldDelimiter = ";;"
	set := componenttest.NewNopTelemetrySettings()
	_, err := cfg.Build(set)
	require.ErrorContains(t, err, "invalid 'delimiter': ';;'")
}

func TestParserBuildFailureBadHeaderConfig(t *testing.T) {
	cfg := NewConfigWithID("test")
	cfg.Header = "testheader"
	cfg.HeaderAttribute = "testheader"
	set := componenttest.NewNopTelemetrySettings()
	_, err := cfg.Build(set)
	require.ErrorContains(t, err, "only one header parameter can be set: 'header' or 'header_attribute'")
}

func TestParserByteFailure(t *testing.T) {
	parser := newTestParser(t)
	_, err := parser.parse([]byte("invalid"))
	require.ErrorContains(t, err, "wrong number of fields: expected 3, found 1")
}

func TestParserStringFailure(t *testing.T) {
	parser := newTestParser(t)
	_, err := parser.parse("invalid")
	require.ErrorContains(t, err, "wrong number of fields: expected 3, found 1")
}

func TestParserInvalidType(t *testing.T) {
	parser := newTestParser(t)
	_, err := parser.parse([]int{})
	require.ErrorContains(t, err, "type '[]int' cannot be parsed as csv")
}

func TestParserInvalidTypeIgnoreQuotes(t *testing.T) {
	parser := newTestParserIgnoreQuotes(t)
	_, err := parser.parse([]int{})
	require.ErrorContains(t, err, "type '[]int' cannot be parsed as csv")
}

func TestParserCSV(t *testing.T) {
	cases := []struct {
		name             string
		configure        func(*Config)
		inputEntries     []entry.Entry
		expectedEntries  []entry.Entry
		expectBuildErr   bool
		expectProcessErr bool
	}{
		{
			"basic",
			func(p *Config) {
				p.Header = testHeader
			},
			[]entry.Entry{
				{
					Body: "stanza,INFO,started agent",
				},
			},
			[]entry.Entry{
				{
					Body: "stanza,INFO,started agent",
					Attributes: map[string]any{
						"name": "stanza",
						"sev":  "INFO",
						"msg":  "started agent",
					},
				},
			},
			false,
			false,
		},
		{
			"basic-different-delimiters",
			func(p *Config) {
				p.Header = testHeader
				p.HeaderDelimiter = ","
				p.FieldDelimiter = "|"
			},
			[]entry.Entry{
				{
					Body: "stanza|INFO|started agent",
				},
			},
			[]entry.Entry{
				{
					Body: "stanza|INFO|started agent",
					Attributes: map[string]any{
						"name": "stanza",
						"sev":  "INFO",
						"msg":  "started agent",
					},
				},
			},
			false,
			false,
		},
		{
			"basic-multiple-static-bodies",
			func(p *Config) {
				p.Header = testHeader
			},
			[]entry.Entry{
				{
					Body: "stanza,INFO,started agent",
				},
				{
					Body: "stanza,ERROR,agent killed",
				},
				{
					Body: "kernel,TRACE,oom",
				},
			},
			[]entry.Entry{
				{
					Body: "stanza,INFO,started agent",
					Attributes: map[string]any{
						"name": "stanza",
						"sev":  "INFO",
						"msg":  "started agent",
					},
				},
				{
					Body: "stanza,ERROR,agent killed",
					Attributes: map[string]any{
						"name": "stanza",
						"sev":  "ERROR",
						"msg":  "agent killed",
					},
				},
				{
					Body: "kernel,TRACE,oom",
					Attributes: map[string]any{
						"name": "kernel",
						"sev":  "TRACE",
						"msg":  "oom",
					},
				},
			},
			false,
			false,
		},
		{
			"advanced",
			func(p *Config) {
				p.Header = "name;address;age;phone;position"
				p.FieldDelimiter = ";"
			},
			[]entry.Entry{
				{
					Body: "stanza;Evergreen;1;555-5555;agent",
				},
			},
			[]entry.Entry{
				{
					Body: "stanza;Evergreen;1;555-5555;agent",
					Attributes: map[string]any{
						"name":     "stanza",
						"address":  "Evergreen",
						"age":      "1",
						"phone":    "555-5555",
						"position": "agent",
					},
				},
			},
			false,
			false,
		},
		{
			"dynamic-fields",
			func(p *Config) {
				p.HeaderAttribute = "Fields"
				p.FieldDelimiter = ","
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"Fields": "name,age,height,number",
					},
					Body: "stanza dev,1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"Fields": "name,age,height,number",
						"name":   "stanza dev",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
					Body: "stanza dev,1,400,555-555-5555",
				},
			},
			false,
			false,
		},
		{
			"dynamic-fields-header-delimiter",
			func(p *Config) {
				p.HeaderAttribute = "Fields"
				p.FieldDelimiter = ","
				p.HeaderDelimiter = "|"
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"Fields": "name|age|height|number",
					},
					Body: "stanza dev,1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"Fields": "name|age|height|number",
						"name":   "stanza dev",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
					Body: "stanza dev,1,400,555-555-5555",
				},
			},
			false,
			false,
		},
		{
			"dynamic-fields-multiple-entries",
			func(p *Config) {
				p.HeaderAttribute = "Fields"
				p.FieldDelimiter = ","
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"Fields": "name,age,height,number",
					},
					Body: "stanza dev,1,400,555-555-5555",
				},
				{
					Attributes: map[string]any{
						"Fields": "x,y",
					},
					Body: "000100,2",
				},
				{
					Attributes: map[string]any{
						"Fields": "a,b,c,d,e,f",
					},
					Body: "1,2,3,4,5,6",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"Fields": "name,age,height,number",
						"name":   "stanza dev",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
					Body: "stanza dev,1,400,555-555-5555",
				},
				{
					Attributes: map[string]any{
						"Fields": "x,y",
						"x":      "000100",
						"y":      "2",
					},
					Body: "000100,2",
				},
				{
					Attributes: map[string]any{
						"Fields": "a,b,c,d,e,f",
						"a":      "1",
						"b":      "2",
						"c":      "3",
						"d":      "4",
						"e":      "5",
						"f":      "6",
					},
					Body: "1,2,3,4,5,6",
				},
			},
			false,
			false,
		},
		{
			"dynamic-fields-tab",
			func(p *Config) {
				p.HeaderAttribute = "columns"
				p.FieldDelimiter = "\t"
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"columns": "name	age	height	number",
					},
					Body: "stanza dev	1	400	555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: func() map[string]any {
						m := map[string]any{
							"name":   "stanza dev",
							"age":    "1",
							"height": "400",
							"number": "555-555-5555",
						}
						m["columns"] = "name	age	height	number"
						return m
					}(),
					Body: "stanza dev	1	400	555-555-5555",
				},
			},
			false,
			false,
		},
		{
			"dynamic-fields-label-missing",
			func(p *Config) {
				p.HeaderAttribute = "Fields"
				p.FieldDelimiter = ","
			},
			[]entry.Entry{
				{
					Body: "stanza dev,1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Body: map[string]any{
						"name":   "stanza dev",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
				},
			},
			false,
			true,
		},
		{
			"missing-header-field",
			func(p *Config) {
				p.FieldDelimiter = ","
			},
			[]entry.Entry{
				{
					Body: "stanza,1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Body: map[string]any{
						"name":   "stanza",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
				},
			},
			true,
			false,
		},
		{
			"mariadb-audit-log",
			func(p *Config) {
				p.Header = "timestamp,serverhost,username,host,connectionid,queryid,operation,database,object,retcode"
			},
			[]entry.Entry{
				{
					Body: "20210316 17:08:01,oiq-int-mysql,load,oiq-int-mysql.bluemedora.localnet,5,0,DISCONNECT,,,0",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"timestamp":    "20210316 17:08:01",
						"serverhost":   "oiq-int-mysql",
						"username":     "load",
						"host":         "oiq-int-mysql.bluemedora.localnet",
						"connectionid": "5",
						"queryid":      "0",
						"operation":    "DISCONNECT",
						"database":     "",
						"object":       "",
						"retcode":      "0",
					},
					Body: "20210316 17:08:01,oiq-int-mysql,load,oiq-int-mysql.bluemedora.localnet,5,0,DISCONNECT,,,0",
				},
			},
			false,
			false,
		},
		{
			"empty field",
			func(p *Config) {
				p.Header = "name,address,age,phone,position"
			},
			[]entry.Entry{
				{
					Body: "stanza,Evergreen,,555-5555,agent",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":     "stanza",
						"address":  "Evergreen",
						"age":      "",
						"phone":    "555-5555",
						"position": "agent",
					},
					Body: "stanza,Evergreen,,555-5555,agent",
				},
			},
			false,
			false,
		},
		{
			"tab delimiter",
			func(p *Config) {
				p.Header = "name	address	age	phone	position"
				p.FieldDelimiter = "\t"
			},
			[]entry.Entry{
				{
					Body: "stanza	Evergreen	1	555-5555	agent",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":     "stanza",
						"address":  "Evergreen",
						"age":      "1",
						"phone":    "555-5555",
						"position": "agent",
					},
					Body: "stanza	Evergreen	1	555-5555	agent",
				},
			},
			false,
			false,
		},
		{
			"comma in quotes",
			func(p *Config) {
				p.Header = "name,address,age,phone,position"
			},
			[]entry.Entry{
				{
					Body: "stanza,\"Evergreen,49508\",1,555-5555,agent",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":     "stanza",
						"address":  "Evergreen,49508",
						"age":      "1",
						"phone":    "555-5555",
						"position": "agent",
					},
					Body: "stanza,\"Evergreen,49508\",1,555-5555,agent",
				},
			},
			false,
			false,
		},
		{
			"quotes in quotes",
			func(p *Config) {
				p.Header = "name,address,age,phone,position"
			},
			[]entry.Entry{
				{
					Body: "\"bob \"\"the man\"\"\",Evergreen,1,555-5555,agent",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":     "bob \"the man\"",
						"address":  "Evergreen",
						"age":      "1",
						"phone":    "555-5555",
						"position": "agent",
					},
					Body: "\"bob \"\"the man\"\"\",Evergreen,1,555-5555,agent",
				},
			},
			false,
			false,
		},
		{
			"missing-header-delimiter-in-header",
			func(p *Config) {
				p.Header = "name:age:height:number"
				p.FieldDelimiter = ","
			},
			[]entry.Entry{
				{
					Body: "stanza,1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
					Body: "stanza,1,400,555-555-5555",
				},
			},
			true,
			false,
		},
		{
			"invalid-delimiter",
			func(p *Config) {
				// expect []rune of length 1
				p.Header = "name,,age,,height,,number"
				p.FieldDelimiter = ",,"
			},
			[]entry.Entry{
				{
					Body: "stanza,1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
					Body: "stanza,1,400,555-555-5555",
				},
			},
			true,
			false,
		},
		{
			"invalid-header-delimiter",
			func(p *Config) {
				// expect []rune of length 1
				p.Header = "name,,age,,height,,number"
				p.HeaderDelimiter = ",,"
			},
			[]entry.Entry{
				{
					Body: "stanza,1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
					Body: "stanza,1,400,555-555-5555",
				},
			},
			true,
			false,
		},
		{
			"parse-failure-num-fields-mismatch",
			func(p *Config) {
				p.Header = "name,age,height,number"
				p.FieldDelimiter = ","
			},
			[]entry.Entry{
				{
					Body: "1,400,555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
					Body: "1,400,555-555-5555",
				},
			},
			false,
			true,
		},
		{
			"parse-failure-wrong-field-delimiter",
			func(p *Config) {
				p.Header = "name,age,height,number"
				p.FieldDelimiter = ","
			},
			[]entry.Entry{
				{
					Body: "stanza:1:400:555-555-5555",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza",
						"age":    "1",
						"height": "400",
						"number": "555-555-5555",
					},
				},
			},
			false,
			true,
		},
		{
			"parse-with-lazy-quotes",
			func(p *Config) {
				p.Header = "name,age,height,number"
				p.FieldDelimiter = ","
				p.LazyQuotes = true
			},
			[]entry.Entry{
				{
					Body: "stanza \"log parser\",1,6ft,5",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza \"log parser\"",
						"age":    "1",
						"height": "6ft",
						"number": "5",
					},
					Body: "stanza \"log parser\",1,6ft,5",
				},
			},
			false,
			false,
		},
		{
			"parse-with-ignore-quotes",
			func(p *Config) {
				p.Header = "name,age,height,number"
				p.FieldDelimiter = ","
				p.IgnoreQuotes = true
			},
			[]entry.Entry{
				{
					Body: "stanza log parser,1,6ft,5",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza log parser",
						"age":    "1",
						"height": "6ft",
						"number": "5",
					},
					Body: "stanza log parser,1,6ft,5",
				},
			},
			false,
			false,
		},
		{
			"parse-with-ignore-quotes-bytes",
			func(p *Config) {
				p.Header = "name,age,height,number"
				p.FieldDelimiter = ","
				p.IgnoreQuotes = true
			},
			[]entry.Entry{
				{
					Body: []byte("stanza log parser,1,6ft,5"),
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza log parser",
						"age":    "1",
						"height": "6ft",
						"number": "5",
					},
					Body: []byte("stanza log parser,1,6ft,5"),
				},
			},
			false,
			false,
		},
		{
			"parse-with-ignore-quotes-invalid-csv",
			func(p *Config) {
				p.Header = "name,age,height,number"
				p.FieldDelimiter = ","
				p.IgnoreQuotes = true
			},
			[]entry.Entry{
				{
					Body: "stanza log parser,\"1,\"6ft,5\"",
				},
			},
			[]entry.Entry{
				{
					Attributes: map[string]any{
						"name":   "stanza log parser",
						"age":    "\"1",
						"height": "\"6ft",
						"number": "5\"",
					},
					Body: "stanza log parser,\"1,\"6ft,5\"",
				},
			},
			false,
			false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NewConfigWithID("test")
			cfg.OutputIDs = []string{"fake"}
			tc.configure(cfg)

			set := componenttest.NewNopTelemetrySettings()
			op, err := cfg.Build(set)
			if tc.expectBuildErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			fake := testutil.NewFakeOutput(t)
			require.NoError(t, op.SetOutputs([]operator.Operator{fake}))

			ots := time.Now()
			for i := range tc.inputEntries {
				inputEntry := tc.inputEntries[i]
				inputEntry.ObservedTimestamp = ots
				err = op.Process(t.Context(), &inputEntry)
				if tc.expectProcessErr {
					require.Error(t, err)
					return
				}
				require.NoError(t, err)

				expectedEntry := tc.expectedEntries[i]
				expectedEntry.ObservedTimestamp = ots
				fake.ExpectEntry(t, &expectedEntry)
			}
		})
	}
}

func TestParserCSVMultiline(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		expected map[string]any
	}{
		{
			"no_newlines",
			"aaaa,bbbb,cccc,dddd,eeee",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "cccc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"first_field",
			"aa\naa,bbbb,cccc,dddd,eeee",
			map[string]any{
				"A": "aa\naa",
				"B": "bbbb",
				"C": "cccc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"middle_field",
			"aaaa,bbbb,cc\ncc,dddd,eeee",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "cc\ncc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"last_field",
			"aaaa,bbbb,cccc,dddd,e\neee",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "cccc",
				"D": "dddd",
				"E": "e\neee",
			},
		},
		{
			"multiple_fields",
			"aaaa,bb\nbb,ccc\nc,dddd,e\neee",
			map[string]any{
				"A": "aaaa",
				"B": "bb\nbb",
				"C": "ccc\nc",
				"D": "dddd",
				"E": "e\neee",
			},
		},
		{
			"multiple_first_field",
			"a\na\na\na,bbbb,cccc,dddd,eeee",
			map[string]any{
				"A": "a\na\na\na",
				"B": "bbbb",
				"C": "cccc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"multiple_middle_field",
			"aaaa,bbbb,c\nc\nc\nc,dddd,eeee",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "c\nc\nc\nc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"multiple_last_field",
			"aaaa,bbbb,cccc,dddd,e\ne\ne\ne",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "cccc",
				"D": "dddd",
				"E": "e\ne\ne\ne",
			},
		},
		{
			"leading_newline",
			"\naaaa,bbbb,cccc,dddd,eeee",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "cccc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"trailing_newline",
			"aaaa,bbbb,cccc,dddd,eeee\n",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "cccc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"leading_newline_field",
			"aaaa,\nbbbb,\ncccc,\ndddd,eeee",
			map[string]any{
				"A": "aaaa",
				"B": "\nbbbb",
				"C": "\ncccc",
				"D": "\ndddd",
				"E": "eeee",
			},
		},
		{
			"trailing_newline_field",
			"aaaa,bbbb\n,cccc\n,dddd\n,eeee",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb\n",
				"C": "cccc\n",
				"D": "dddd\n",
				"E": "eeee",
			},
		},
		{
			"empty_lines_unquoted",
			"aa\n\naa,bbbb,c\n\nccc,dddd,eee\n\ne",
			map[string]any{
				"A": "aa\naa",
				"B": "bbbb",
				"C": "c\nccc",
				"D": "dddd",
				"E": "eee\ne",
			},
		},
		{
			"empty_lines_quoted",
			"\"aa\n\naa\",bbbb,\"c\n\nccc\",dddd,\"eee\n\ne\"",
			map[string]any{
				"A": "aa\n\naa",
				"B": "bbbb",
				"C": "c\n\nccc",
				"D": "dddd",
				"E": "eee\n\ne",
			},
		},
		{
			"everything",
			"\n\na\na\n\naa,\n\nbb\nbb\n\n,\"cc\ncc\n\n\",\ndddd\n,eeee\n\n",
			map[string]any{
				"A": "a\na\naa",
				"B": "\nbb\nbb\n",
				"C": "cc\ncc\n\n",
				"D": "\ndddd\n",
				"E": "eeee",
			},
		},
		{
			"literal_return",
			`aaaa,bb
bb,cccc,dd
dd,eeee`,
			map[string]any{
				"A": "aaaa",
				"B": "bb\nbb",
				"C": "cccc",
				"D": "dd\ndd",
				"E": "eeee",
			},
		},
		{
			"return_in_quotes",
			"aaaa,\"bbbb\",\"cc\ncc\",dddd,eeee",
			map[string]any{
				"A": "aaaa",
				"B": "bbbb",
				"C": "cc\ncc",
				"D": "dddd",
				"E": "eeee",
			},
		},
		{
			"return_in_double_quotes",
			`aaaa,"""bbbb""","""cc
cc""",dddd,eeee`,
			map[string]any{
				"A": "aaaa",
				"B": "\"bbbb\"",
				"C": "\"cc\ncc\"",
				"D": "dddd",
				"E": "eeee",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NewConfigWithID("test")
			cfg.ParseTo = entry.RootableField{Field: entry.NewBodyField()}
			cfg.OutputIDs = []string{"fake"}
			cfg.Header = "A,B,C,D,E"

			set := componenttest.NewNopTelemetrySettings()
			op, err := cfg.Build(set)
			require.NoError(t, err)

			fake := testutil.NewFakeOutput(t)
			require.NoError(t, op.SetOutputs([]operator.Operator{fake}))

			entry := entry.New()
			entry.Body = tc.input
			err = op.Process(t.Context(), entry)
			require.NoError(t, err)
			fake.ExpectBody(t, tc.expected)
			fake.ExpectNoEntry(t, 100*time.Millisecond)
		})
	}
}

func TestParserCSVInvalidJSONInput(t *testing.T) {
	t.Run("basic", func(t *testing.T) {
		cfg := NewConfigWithID("test")
		cfg.OutputIDs = []string{"fake"}
		cfg.Header = testHeader

		set := componenttest.NewNopTelemetrySettings()
		op, err := cfg.Build(set)
		require.NoError(t, err)

		fake := testutil.NewFakeOutput(t)
		require.NoError(t, op.SetOutputs([]operator.Operator{fake}))

		entry := entry.New()
		entry.Body = "{\"name\": \"stanza\"}"
		err = op.Process(t.Context(), entry)
		require.Error(t, err, "parse error on line 1, column 1: bare \" in non-quoted-field")
		fake.ExpectBody(t, "{\"name\": \"stanza\"}")
	})
}

func TestBuildParserCSV(t *testing.T) {
	newBasicParser := func() *Config {
		cfg := NewConfigWithID("test")
		cfg.OutputIDs = []string{"test"}
		cfg.Header = "name,position,number"
		cfg.FieldDelimiter = ","
		return cfg
	}

	t.Run("BasicConfig", func(t *testing.T) {
		c := newBasicParser()
		set := componenttest.NewNopTelemetrySettings()
		_, err := c.Build(set)
		require.NoError(t, err)
	})

	t.Run("MissingHeaderField", func(t *testing.T) {
		c := newBasicParser()
		c.Header = ""
		set := componenttest.NewNopTelemetrySettings()
		_, err := c.Build(set)
		require.Error(t, err)
	})

	t.Run("InvalidHeaderFieldMissingDelimiter", func(t *testing.T) {
		c := newBasicParser()
		c.Header = "name"
		set := componenttest.NewNopTelemetrySettings()
		_, err := c.Build(set)
		require.ErrorContains(t, err, "missing field delimiter in header")
	})

	t.Run("InvalidHeaderFieldWrongDelimiter", func(t *testing.T) {
		c := newBasicParser()
		c.Header = "name;position;number"
		set := componenttest.NewNopTelemetrySettings()
		_, err := c.Build(set)
		require.Error(t, err)
	})

	t.Run("InvalidDelimiter", func(t *testing.T) {
		c := newBasicParser()
		c.Header = "name,position,number"
		c.FieldDelimiter = ":"
		set := componenttest.NewNopTelemetrySettings()
		_, err := c.Build(set)
		require.ErrorContains(t, err, "missing field delimiter in header")
	})
}

// TestParserCSVDoesNotSplitBatches verifies that the csv parser processes a
// batch of entries without splitting it, when using a static header.
func TestParserCSVDoesNotSplitBatches(t *testing.T) {
	output := &testutil.Operator{}
	output.On("ID").Return("test-output")
	output.On("CanProcess").Return(true)
	output.On("ProcessBatch", mock.Anything, mock.Anything).Return(nil)

	cfg := NewConfigWithID("test")
	cfg.Header = testHeader
	cfg.OutputIDs = []string{"test-output"}
	set := componenttest.NewNopTelemetrySettings()
	op, err := cfg.Build(set)
	require.NoError(t, err)
	require.NoError(t, op.SetOutputs([]operator.Operator{output}))

	ctx := t.Context()
	entry1 := entry.New()
	entry1.Body = "stanza,INFO,started"
	entry2 := entry.New()
	entry2.Body = "stanza,ERROR,failed"
	entry3 := entry.New()
	entry3.Body = "stanza,DEBUG,tracing"
	testEntries := []*entry.Entry{entry1, entry2, entry3}

	require.NoError(t, op.ProcessBatch(ctx, testEntries))

	// A single ProcessBatch call with all three entries proves the batch was not split.
	output.AssertCalled(t, "ProcessBatch", ctx, mock.MatchedBy(func(entries []*entry.Entry) bool {
		return len(entries) == 3
	}))
	output.AssertNumberOfCalls(t, "ProcessBatch", 1)
}

// TestParserCSVDynamicHeaderDoesNotSplitBatches verifies that the csv parser
// processes a batch of entries without splitting it, even when the header is
// dynamically generated from a per-entry attribute.
func TestParserCSVDynamicHeaderDoesNotSplitBatches(t *testing.T) {
	output := &testutil.Operator{}
	output.On("ID").Return("test-output")
	output.On("CanProcess").Return(true)
	output.On("ProcessBatch", mock.Anything, mock.Anything).Return(nil)

	cfg := NewConfigWithID("test")
	cfg.HeaderAttribute = "Fields"
	cfg.OutputIDs = []string{"test-output"}
	set := componenttest.NewNopTelemetrySettings()
	op, err := cfg.Build(set)
	require.NoError(t, err)
	require.NoError(t, op.SetOutputs([]operator.Operator{output}))

	ctx := t.Context()
	// Entries carry different headers to exercise the per-entry parse function.
	entry1 := entry.New()
	entry1.Body = "stanza,INFO,started"
	entry1.Attributes = map[string]any{"Fields": "name,sev,msg"}
	entry2 := entry.New()
	entry2.Body = "stanza,failed"
	entry2.Attributes = map[string]any{"Fields": "name,msg"}
	testEntries := []*entry.Entry{entry1, entry2}

	require.NoError(t, op.ProcessBatch(ctx, testEntries))

	output.AssertCalled(t, "ProcessBatch", ctx, mock.MatchedBy(func(entries []*entry.Entry) bool {
		return len(entries) == 2
	}))
	output.AssertNumberOfCalls(t, "ProcessBatch", 1)
}

// TestParserCSVDynamicHeaderMissingAttribute verifies that when an entry in a
// batch is missing its header attribute, an error is returned while the rest of
// the batch is still processed and forwarded in a single batch.
func TestParserCSVDynamicHeaderMissingAttribute(t *testing.T) {
	output := &testutil.Operator{}
	output.On("ID").Return("test-output")
	output.On("CanProcess").Return(true)
	output.On("ProcessBatch", mock.Anything, mock.Anything).Return(nil)

	cfg := NewConfigWithID("test")
	cfg.HeaderAttribute = "Fields"
	cfg.OutputIDs = []string{"test-output"}
	set := componenttest.NewNopTelemetrySettings()
	op, err := cfg.Build(set)
	require.NoError(t, err)
	require.NoError(t, op.SetOutputs([]operator.Operator{output}))

	ctx := t.Context()
	good := entry.New()
	good.Body = "stanza,INFO,started"
	good.Attributes = map[string]any{"Fields": "name,sev,msg"}
	bad := entry.New() // no "Fields" attribute
	bad.Body = "stanza,INFO,started"
	testEntries := []*entry.Entry{good, bad}

	err = op.ProcessBatch(ctx, testEntries)
	require.ErrorContains(t, err, "failed to read dynamic header attribute Fields")

	// The valid entry is still forwarded as a single batch; the bad entry is dropped.
	output.AssertCalled(t, "ProcessBatch", ctx, mock.MatchedBy(func(entries []*entry.Entry) bool {
		return len(entries) == 1
	}))
	output.AssertNumberOfCalls(t, "ProcessBatch", 1)
}

// TestParserCSVDynamicHeaderSkipsEntry verifies that an entry skipped by the
// if expression is forwarded even when it has no header attribute.
func TestParserCSVDynamicHeaderSkipsEntry(t *testing.T) {
	output := &testutil.Operator{}
	output.On("ID").Return("test-output")
	output.On("CanProcess").Return(true)
	output.On("Process", mock.Anything, mock.Anything).Return(nil)

	cfg := NewConfigWithID("test")
	cfg.HeaderAttribute = "Fields"
	cfg.IfExpr = "attributes.Fields != nil"
	cfg.OutputIDs = []string{"test-output"}
	set := componenttest.NewNopTelemetrySettings()
	op, err := cfg.Build(set)
	require.NoError(t, err)
	require.NoError(t, op.SetOutputs([]operator.Operator{output}))

	e := entry.New() // no "Fields" attribute
	e.Body = "not a csv line"

	require.NoError(t, op.Process(t.Context(), e))
	output.AssertCalled(t, "Process", mock.Anything, e)
}
