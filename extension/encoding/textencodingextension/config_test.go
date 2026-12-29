// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package textencodingextension

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func Test_DefaultConfig(t *testing.T) {
	c := createDefaultConfig().(*Config)
	require.NoError(t, c.Validate())
}

func Test_ConfigValidate_Encoding(t *testing.T) {
	c := &Config{Encoding: "bbq"}
	require.Error(t, c.Validate())
}

func Test_ConfigValidate_Unmarshaler(t *testing.T) {
	c := createDefaultConfig().(*Config)
	c.UnmarshalingSeparator = `??\`
	require.Error(t, c.Validate())
}

func Test_ConfigValidate_Structured(t *testing.T) {
	c := createDefaultConfig().(*Config)
	c.UnmarshalingRegex = `^(?P<level>\w+): (?P<message>.*)$`
	require.NoError(t, c.Validate())

	noNamed := createDefaultConfig().(*Config)
	noNamed.UnmarshalingRegex = `^(\w+): (.*)$`
	require.Error(t, noNamed.Validate())

	invalidRegex := createDefaultConfig().(*Config)
	invalidRegex.UnmarshalingRegex = `[`
	require.Error(t, invalidRegex.Validate())

	onlyFieldSep := createDefaultConfig().(*Config)
	onlyFieldSep.FieldSeparator = ","
	require.Error(t, onlyFieldSep.Validate())

	onlyKVSep := createDefaultConfig().(*Config)
	onlyKVSep.KeyValueSeparator = ":"
	require.Error(t, onlyKVSep.Validate())

	bothModes := createDefaultConfig().(*Config)
	bothModes.UnmarshalingRegex = `^(?P<msg>.*)$`
	bothModes.FieldSeparator = ","
	bothModes.KeyValueSeparator = ":"
	require.Error(t, bothModes.Validate())

	kvValid := createDefaultConfig().(*Config)
	kvValid.FieldSeparator = ","
	kvValid.KeyValueSeparator = ":"
	require.NoError(t, kvValid.Validate())
}
