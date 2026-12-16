// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.uber.org/multierr"
)

func TestErrorConditionShouldFailover(t *testing.T) {
	permanentTrue := true
	contains := &ErrorCondition{Contains: []string{"network failure", "connection refused"}}
	onlyRetryable := &ErrorCondition{Permanent: new(bool)}
	onlyPermanent := &ErrorCondition{Permanent: &permanentTrue}
	containsAndRetryable := &ErrorCondition{Contains: []string{"network failure"}, Permanent: new(bool)}

	tests := []struct {
		name string
		cond *ErrorCondition
		err  error
		want bool
	}{
		{name: "contains: nil error", cond: contains, err: nil, want: false},
		{name: "contains: substring matches", cond: contains, err: errors.New("connection reset: network failure while exporting"), want: true},
		{name: "contains: substring does not match", cond: contains, err: errors.New("sending_queue is full: data dropped"), want: false},
		{name: "contains: case-insensitive", cond: contains, err: errors.New("Network Failure"), want: true},
		{name: "contains: any substring may match", cond: contains, err: errors.New("CONNECTION REFUSED"), want: true},

		{name: "permanent false: nil error", cond: onlyRetryable, err: nil, want: false},
		{name: "permanent false: permanent error", cond: onlyRetryable, err: consumererror.NewPermanent(errors.New("network failure")), want: false},
		{name: "permanent false: retryable error", cond: onlyRetryable, err: errors.New("network failure"), want: true},
		{name: "permanent true: permanent error", cond: onlyPermanent, err: consumererror.NewPermanent(errors.New("network failure")), want: true},
		{name: "permanent true: retryable error", cond: onlyPermanent, err: errors.New("network failure"), want: false},

		{name: "contains and permanent: all checks match", cond: containsAndRetryable, err: errors.New("network failure"), want: true},
		{name: "contains and permanent: permanent check fails", cond: containsAndRetryable, err: consumererror.NewPermanent(errors.New("network failure")), want: false},
		{name: "contains and permanent: contains check fails", cond: containsAndRetryable, err: errors.New("queue full"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.cond.ShouldFailover(tt.err))
		})
	}
}

func TestErrorConditionShouldFailoverMultiplePipelines(t *testing.T) {
	permanentTrue := true
	permanentErr := consumererror.NewPermanent(errors.New("bad request"))
	networkErr := errors.New("network failure")
	queueErr := errors.New("queue full")

	tests := []struct {
		name string
		cond *ErrorCondition
		err  error
		want bool
	}{
		{
			name: "contains matches one pipeline",
			cond: &ErrorCondition{Contains: []string{"network failure"}},
			err:  multierr.Combine(queueErr, networkErr),
			want: true,
		},
		{
			name: "contains matches no pipeline",
			cond: &ErrorCondition{Contains: []string{"network failure"}},
			err:  multierr.Combine(queueErr, permanentErr),
			want: false,
		},
		{
			name: "permanent:false matches the retryable pipeline",
			cond: &ErrorCondition{Permanent: new(bool)},
			err:  multierr.Combine(permanentErr, networkErr),
			want: true,
		},
		{
			name: "permanent:false matches no pipeline",
			cond: &ErrorCondition{Permanent: new(bool)},
			err:  multierr.Combine(permanentErr, consumererror.NewPermanent(queueErr)),
			want: false,
		},
		{
			name: "permanent:true matches the permanent pipeline",
			cond: &ErrorCondition{Permanent: &permanentTrue},
			err:  multierr.Combine(networkErr, permanentErr),
			want: true,
		},
		{
			name: "all checks must match the same pipeline",
			cond: &ErrorCondition{Contains: []string{"network failure"}, Permanent: &permanentTrue},
			err:  multierr.Combine(networkErr, permanentErr),
			want: false,
		},
		{
			name: "all checks match one pipeline",
			cond: &ErrorCondition{Contains: []string{"network failure"}, Permanent: &permanentTrue},
			err:  multierr.Combine(queueErr, consumererror.NewPermanent(networkErr)),
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.cond.ShouldFailover(tt.err))
		})
	}
}

func TestErrorConditionValidate(t *testing.T) {
	assert.NoError(t, (&ErrorCondition{Contains: []string{"network failure"}}).Validate())
	assert.NoError(t, (&ErrorCondition{Permanent: new(bool)}).Validate())
	assert.NoError(t, (&ErrorCondition{Contains: []string{"network failure"}, Permanent: new(bool)}).Validate())
	assert.ErrorIs(t, (&ErrorCondition{}).Validate(), errEmptyErrorCondition)
	assert.ErrorIs(t, (&ErrorCondition{Contains: []string{""}}).Validate(), errEmptyErrorContains)
	assert.ErrorIs(t, (&ErrorCondition{Contains: []string{"network failure", ""}}).Validate(), errEmptyErrorContains)
	assert.ErrorIs(t, (&ErrorCondition{Contains: []string{""}, Permanent: new(bool)}).Validate(), errEmptyErrorContains)
}

func TestConditionsConfigValidate(t *testing.T) {
	assert.ErrorIs(t, (&ConditionsConfig{}).Validate(), errNoConditionDefined)
	assert.NoError(t, (&ConditionsConfig{ErrorCond: &ErrorCondition{}}).Validate())
	assert.NoError(t, (&ConditionsConfig{ErrorCond: &ErrorCondition{Contains: []string{"network failure"}}}).Validate())
}

func TestBuildCondition(t *testing.T) {
	assert.Nil(t, buildCondition(nil), "nil config must build no condition")

	cond := buildCondition(&ConditionsConfig{ErrorCond: &ErrorCondition{Contains: []string{"network failure"}}})
	require.NotNil(t, cond)
	assert.True(t, cond.ShouldFailover(errors.New("network failure")))
	assert.False(t, cond.ShouldFailover(errors.New("queue full")))
}
