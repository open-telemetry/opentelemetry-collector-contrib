// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package detectors

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDefault(t *testing.T) {
	assert.Equal(t, []string{"config", "azure", "ecs", "ec2", "gcp", "kubernetes", "system"}, Default())
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name string
		list []string
		err  string
	}{
		{name: "default", list: Default()},
		{name: "subset", list: []string{"kubernetes", "ec2", "system"}},
		{name: "nil", list: nil, err: "at least one hostname detector is required"},
		{name: "empty", list: []string{}, err: "at least one hostname detector is required"},
		{name: "invalid", list: []string{"config", "alibaba"}, err: `invalid hostname detector "alibaba", valid values are: config, azure, ecs, ec2, gcp, kubernetes, system`},
		{name: "duplicate", list: []string{"gcp", "system", "gcp"}, err: `duplicate hostname detector "gcp"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.list)
			if tt.err == "" {
				assert.NoError(t, err)
			} else {
				assert.EqualError(t, err, tt.err)
			}
		})
	}
}
