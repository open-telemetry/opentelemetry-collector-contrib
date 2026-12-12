// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package helper

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/operatortest"
)

func TestUnmarshalByteSize(t *testing.T) {
	operatortest.ConfigUnmarshalTests{
		DefaultConfig: newHelpersConfig(),
		TestsFile:     filepath.Join(".", "testdata", "bytesize.yaml"),
		Tests: []operatortest.ConfigUnmarshalTest{
			{
				Name: `valid_0`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(0)
					return c
				}(),
			},
			{
				Name: `valid_1`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1)
					return c
				}(),
			},
			{
				Name: `valid_3.3`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(3)
					return c
				}(),
			},
			{
				Name: `valid_10101010`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(10101010)
					return c
				}(),
			},
			{
				Name: `valid_0.01`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(0)
					return c
				}(),
			},
			{
				Name: `valid_1kb`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1000)
					return c
				}(),
			},
			{
				Name: `valid_1KB`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1000)
					return c
				}(),
			},
			{
				Name: `valid_1kib`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1024)
					return c
				}(),
			},
			{
				Name: `valid_1KiB`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1024)
					return c
				}(),
			},
			{
				Name: `valid_1mb`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1000 * 1000)
					return c
				}(),
			},
			{
				Name: `valid_1mib`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1024 * 1024)
					return c
				}(),
			},
			{
				Name: `valid_1gb`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1000 * 1000 * 1000)
					return c
				}(),
			},
			{
				Name: `valid_1gib`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1024 * 1024 * 1024)
					return c
				}(),
			},
			{
				Name: `valid_1tb`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1000 * 1000 * 1000 * 1000)
					return c
				}(),
			},
			{
				Name: `valid_1tib`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1024 * 1024 * 1024 * 1024)
					return c
				}(),
			},
			{
				Name: `valid_1pB`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1000 * 1000 * 1000 * 1000 * 1000)
					return c
				}(),
			},
			{
				Name: `valid_1pib`,
				Expect: func() *helpersConfig {
					c := newHelpersConfig()
					c.Size = ByteSize(1024 * 1024 * 1024 * 1024 * 1024)
					return c
				}(),
			},
			{
				Name:               `invalid_3ii3`,
				ExpectUnmarshalErr: true,
			},
			{
				Name:               `invalid_--ii3`,
				ExpectUnmarshalErr: true,
			},
			{
				Name:               `invalid_map`,
				ExpectUnmarshalErr: true,
			},
			{
				Name:               `invalid_map2`,
				ExpectUnmarshalErr: true,
			},
		},
	}.Run(t)
}

func TestByteSizeUnmarshalTextPrecision(t *testing.T) {
	tests := []struct {
		input  string
		expect ByteSize
	}{
		{input: "2.3kb", expect: 2300},
		{input: "1.1kb", expect: 1100},
		{input: "16777217kb", expect: 16777217000},
		{input: "123456789mib", expect: 123456789 * 1024 * 1024},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			var got ByteSize
			require.NoError(t, got.UnmarshalText([]byte(tt.input)))
			require.Equal(t, tt.expect, got)
		})
	}
}
