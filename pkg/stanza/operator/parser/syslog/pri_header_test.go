// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package syslog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHasPriHeader(t *testing.T) {
	cases := []struct {
		name     string
		msg      string
		expected bool
	}{
		{name: "one digit", msg: "<0>Sep 24 16:47:33 host app: msg", expected: true},
		{name: "two digits", msg: "<34>Sep 24 16:47:33 host app: msg", expected: true},
		{name: "three digits", msg: "<191>1 2015-08-05T21:58:59.693Z host app - - - msg", expected: true},
		{name: "header only", msg: "<12>", expected: true},
		{name: "no header", msg: "Sep 24 16:47:33 host app: msg", expected: false},
		{name: "angle brackets later in message", msg: "Sep 24 16:47:33 host app: read <12> bytes", expected: false},
		{name: "leading whitespace", msg: " <12>Sep 24 16:47:33 host app: msg", expected: false},
		{name: "too many digits", msg: "<1234>Sep 24 16:47:33 host app: msg", expected: false},
		{name: "no digits", msg: "<>Sep 24 16:47:33 host app: msg", expected: false},
		{name: "not a number", msg: "<abc>Sep 24 16:47:33 host app: msg", expected: false},
		{name: "unclosed", msg: "<12 Sep 24 16:47:33 host app: msg", expected: false},
		{name: "empty", msg: "", expected: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, hasPriHeader([]byte(tc.msg)))
		})
	}
}
