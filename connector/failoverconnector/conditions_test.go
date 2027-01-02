// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/connector"
	"go.opentelemetry.io/collector/connector/connectortest"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/consumer/consumererror"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pipeline"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector/internal/metadata"
)

func TestShouldFailover(t *testing.T) {
	networkErr := errors.New("connection reset: network failure while exporting")
	queueErr := errors.New("sending_queue is full: data dropped")
	permanentErr := consumererror.NewPermanent(errors.New("bad request"))
	permanentNetworkErr := consumererror.NewPermanent(errors.New("network failure"))

	onError := func(m *ErrorMatcher) *ConditionMatcher { return &ConditionMatcher{Error: m} }
	includeContains := &ConditionsConfig{Include: onError(&ErrorMatcher{Contains: []string{"network failure", "connection refused"}})}
	includePermanent := &ConditionsConfig{Include: onError(&ErrorMatcher{Class: ErrorClassPermanent})}
	includeRetryable := &ConditionsConfig{Include: onError(&ErrorMatcher{Class: ErrorClassRetryable})}
	includeContainsAndPermanent := &ConditionsConfig{Include: onError(&ErrorMatcher{Contains: []string{"network failure"}, Class: ErrorClassPermanent})}
	excludePermanent := &ConditionsConfig{Exclude: onError(&ErrorMatcher{Class: ErrorClassPermanent})}
	includeContainsExcludePermanent := &ConditionsConfig{
		Include: onError(&ErrorMatcher{Contains: []string{"network failure"}}),
		Exclude: onError(&ErrorMatcher{Class: ErrorClassPermanent}),
	}
	deprecatedError := &ConditionsConfig{ErrorCond: &ErrorCondition{Contains: []string{"network failure"}}}
	includeAndDeprecatedError := &ConditionsConfig{
		Include:   onError(&ErrorMatcher{Contains: []string{"sending_queue"}}),
		ErrorCond: &ErrorCondition{Contains: []string{"network failure"}},
	}

	tests := []struct {
		name string
		cond *ConditionsConfig
		err  error
		want bool
	}{
		{name: "nil error", cond: includeContains, err: nil, want: false},

		{name: "include contains: substring matches", cond: includeContains, err: networkErr, want: true},
		{name: "include contains: substring does not match", cond: includeContains, err: queueErr, want: false},
		{name: "include contains: case-insensitive", cond: includeContains, err: errors.New("CONNECTION REFUSED"), want: true},

		{name: "include permanent: permanent error", cond: includePermanent, err: permanentErr, want: true},
		{name: "include permanent: retryable error", cond: includePermanent, err: queueErr, want: false},
		{name: "include retryable: retryable error", cond: includeRetryable, err: queueErr, want: true},
		{name: "include retryable: permanent error", cond: includeRetryable, err: permanentErr, want: false},

		{name: "include contains and class: both match", cond: includeContainsAndPermanent, err: permanentNetworkErr, want: true},
		{name: "include contains and class: only contains matches", cond: includeContainsAndPermanent, err: networkErr, want: false},
		{name: "include contains and class: only class matches", cond: includeContainsAndPermanent, err: permanentErr, want: false},
		{name: "include contains and class: neither matches", cond: includeContainsAndPermanent, err: queueErr, want: false},

		{name: "exclude only: excluded error", cond: excludePermanent, err: permanentErr, want: false},
		{name: "exclude only: other errors fail over", cond: excludePermanent, err: queueErr, want: true},

		{name: "exclude wins over include", cond: includeContainsExcludePermanent, err: permanentNetworkErr, want: false},
		{name: "included and not excluded", cond: includeContainsExcludePermanent, err: networkErr, want: true},
		{name: "not included", cond: includeContainsExcludePermanent, err: queueErr, want: false},

		{name: "deprecated error: substring matches", cond: deprecatedError, err: networkErr, want: true},
		{name: "deprecated error: substring does not match", cond: deprecatedError, err: queueErr, want: false},
		{name: "include takes precedence over deprecated error: include matches", cond: includeAndDeprecatedError, err: queueErr, want: true},
		{name: "include takes precedence over deprecated error: only deprecated error matches", cond: includeAndDeprecatedError, err: networkErr, want: false},

		{name: "multiple pipelines: one pipeline included", cond: includeContains, err: multierr.Combine(queueErr, networkErr), want: true},
		{name: "multiple pipelines: no pipeline included", cond: includeContains, err: multierr.Combine(queueErr, permanentErr), want: false},
		{name: "multiple pipelines: one pipeline not excluded", cond: excludePermanent, err: multierr.Combine(permanentErr, queueErr), want: true},
		{name: "multiple pipelines: every pipeline excluded", cond: excludePermanent, err: multierr.Combine(permanentErr, permanentNetworkErr), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, buildCondition(tt.cond).ShouldFailover(tt.err))
		})
	}
}

func TestConditionsValidate(t *testing.T) {
	assert.ErrorIs(t, (&ConditionsConfig{}).Validate(), errNoConditionDefined)
	assert.ErrorIs(t, (&ConditionsConfig{ErrorCond: &ErrorCondition{}, Include: &ConditionMatcher{}}).Validate(), errErrorAndInclude)
	assert.NoError(t, (&ConditionsConfig{ErrorCond: &ErrorCondition{}, Exclude: &ConditionMatcher{}}).Validate())

	assert.NoError(t, (&ConditionMatcher{Error: &ErrorMatcher{}}).Validate())
	assert.ErrorIs(t, (&ConditionMatcher{}).Validate(), errEmptyConditionMatcher)

	assert.NoError(t, (&ErrorMatcher{Contains: []string{"network failure"}}).Validate())
	assert.NoError(t, (&ErrorMatcher{Class: ErrorClassRetryable}).Validate())
	assert.ErrorIs(t, (&ErrorMatcher{}).Validate(), errEmptyErrorMatcher)
	assert.ErrorIs(t, (&ErrorMatcher{Contains: []string{"network failure", ""}}).Validate(), errEmptyErrorContains)
	assert.ErrorIs(t, (&ErrorMatcher{Class: "fatal"}).Validate(), errInvalidErrorClass)

	assert.NoError(t, (&ErrorCondition{Contains: []string{"network failure"}}).Validate())
	assert.ErrorIs(t, (&ErrorCondition{}).Validate(), errEmptyErrorCondition)
	assert.ErrorIs(t, (&ErrorCondition{Contains: []string{""}}).Validate(), errEmptyErrorCondition)
}

func TestBuildConditionNil(t *testing.T) {
	assert.Nil(t, buildCondition(nil))
}

func TestDeprecatedErrorConditionWarning(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	set := connectortest.NewNopSettings(metadata.Type)
	set.Logger = zap.New(core)

	first := pipeline.NewIDWithName(pipeline.SignalTraces, "first")
	cfg := &Config{
		PipelinePriority: [][]pipeline.ID{{first}},
		RetryInterval:    time.Minute,
		Condition:        configoptional.Some(ConditionsConfig{ErrorCond: &ErrorCondition{Contains: []string{"network failure"}}}),
	}
	router := connector.NewTracesRouter(map[pipeline.ID]consumer.Traces{first: consumertest.NewNop()})
	conn, err := NewFactory().CreateTracesToTraces(t.Context(), set, cfg, router.(consumer.Traces))
	require.NoError(t, err)
	defer func() {
		assert.NoError(t, conn.Shutdown(t.Context()))
	}()

	assert.Equal(t, 1, logs.FilterMessageSnippet("condition.error is deprecated").Len())
}
