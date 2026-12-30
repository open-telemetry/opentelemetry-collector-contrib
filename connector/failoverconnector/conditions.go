// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"

import (
	"errors"
	"slices"
	"strings"

	"go.opentelemetry.io/collector/consumer/consumererror"
)

var (
	errNoConditionDefined              = errors.New("condition must define at least one of 'include' or 'exclude'")
	errErrorAndInclude                 = errors.New("'error' is deprecated and cannot be used together with 'include'")
	errEmptyErrorContains              = errors.New("'contains' must not contain empty strings")
	errEmptyErrorCondition             = errors.New("error condition must define non-empty 'contains' strings")
	errEmptyConditionMatcher           = errors.New("'include' and 'exclude' must define at least one condition, such as 'error'")
	errEmptyErrorMatcher               = errors.New("'error' must define at least one of 'contains' or 'class'")
	errInvalidErrorClass               = errors.New("'class' must be one of 'permanent' or 'retryable'")
	_                        Condition = (*conditionFilter)(nil)
	_                        matcher   = (*ConditionMatcher)(nil)
	_                        matcher   = (*ErrorMatcher)(nil)
)

// matcher reports whether a single, non-joined error matches a condition.
type matcher interface {
	matches(err error) bool
}

// ErrorClass classifies downstream errors by whether retrying them can succeed.
type ErrorClass string

const (
	// ErrorClassPermanent matches errors marked permanent with consumererror.NewPermanent.
	ErrorClassPermanent ErrorClass = "permanent"
	// ErrorClassRetryable matches errors that are not permanent.
	ErrorClassRetryable ErrorClass = "retryable"
)

// ConditionsConfig decides when the connector fails over.
// A failure triggers failover when it matches Include and does not match Exclude.
type ConditionsConfig struct {
	// Include lists the conditions that trigger failover. When omitted, every
	// failure that does not match Exclude triggers failover.
	Include *ConditionMatcher `mapstructure:"include"`

	// Exclude lists the conditions that never trigger failover, even when they match Include.
	Exclude *ConditionMatcher `mapstructure:"exclude"`

	// Deprecated: [v0.168.0] Use Include.Error.Contains instead.
	ErrorCond *ErrorCondition `mapstructure:"error"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate ensures at least one matcher is set and that the deprecated
// error condition is not combined with Include.
func (c *ConditionsConfig) Validate() error {
	if c.Include == nil && c.Exclude == nil && c.ErrorCond == nil {
		return errNoConditionDefined
	}
	if c.ErrorCond != nil && c.Include != nil {
		return errErrorAndInclude
	}
	return nil
}

// ConditionMatcher plugs in all the available condition types. A failure
// matches when it matches any of the configured condition types.
// Implements the matcher interface.
type ConditionMatcher struct {
	// Error matches downstream errors.
	Error *ErrorMatcher `mapstructure:"error"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate ensures at least one condition type is set.
func (m *ConditionMatcher) Validate() error {
	if m.Error == nil {
		return errEmptyConditionMatcher
	}
	return nil
}

func (m *ConditionMatcher) matches(err error) bool {
	return m.Error != nil && m.Error.matches(err)
}

// ErrorMatcher matches downstream errors. An error matches when it matches
// all of the configured fields.
// Implements the matcher interface.
type ErrorMatcher struct {
	// Contains lists case-insensitive substrings matched against the error message.
	// The message must contain at least one of them.
	Contains []string `mapstructure:"contains"`

	// Class matches errors by their classification: "permanent" or "retryable".
	Class ErrorClass `mapstructure:"class"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate ensures the matcher defines at least one usable field.
func (m *ErrorMatcher) Validate() error {
	if len(m.Contains) == 0 && m.Class == "" {
		return errEmptyErrorMatcher
	}
	if slices.Contains(m.Contains, "") {
		return errEmptyErrorContains
	}
	switch m.Class {
	case "", ErrorClassPermanent, ErrorClassRetryable:
	default:
		return errInvalidErrorClass
	}
	return nil
}

func (m *ErrorMatcher) matches(err error) bool {
	if m.Class != "" && consumererror.IsPermanent(err) != (m.Class == ErrorClassPermanent) {
		return false
	}
	if len(m.Contains) == 0 {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, value := range m.Contains {
		if strings.Contains(message, strings.ToLower(value)) {
			return true
		}
	}
	return false
}

// ErrorCondition is the deprecated form of Include.Error.Contains.
type ErrorCondition struct {
	// Contains lists case-insensitive substrings matched against downstream errors.
	// An error matching any substring triggers failover.
	Contains []string `mapstructure:"contains"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate ensures the error condition has a usable match string.
func (c *ErrorCondition) Validate() error {
	if len(c.Contains) == 0 || slices.Contains(c.Contains, "") {
		return errEmptyErrorCondition
	}
	return nil
}

type Condition interface {
	// ShouldFailover determines if the connector should failover based on current consumer error
	ShouldFailover(err error) bool
}

type conditionFilter struct {
	include matcher
	exclude matcher
}

// ShouldFailover reports whether err should trigger failover.
// A nil error never triggers failover. A priority level with several
// pipelines returns their errors combined; it fails over when any of them
// should trigger failover.
func (f *conditionFilter) ShouldFailover(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), f.ShouldFailover)
	}
	if f.exclude != nil && f.exclude.matches(err) {
		return false
	}
	return f.include == nil || f.include.matches(err)
}

func buildCondition(c *ConditionsConfig) Condition {
	if c == nil {
		return nil
	}
	// Only non-nil matchers are assigned: a nil pointer stored in an
	// interface is not equal to nil.
	f := &conditionFilter{}
	switch {
	case c.Include != nil:
		f.include = c.Include
	case c.ErrorCond != nil:
		f.include = &ErrorMatcher{Contains: c.ErrorCond.Contains}
	}
	if c.Exclude != nil {
		f.exclude = c.Exclude
	}
	return f
}
