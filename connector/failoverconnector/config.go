// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package failoverconnector // import "github.com/open-telemetry/opentelemetry-collector-contrib/connector/failoverconnector"

import (
	"errors"
	"time"

	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/pipeline"
)

var (
	errNoPipelinePriority    = errors.New("No pipelines are defined in the priority list")
	errInvalidRetryIntervals = errors.New("Retry interval must be positive")
	errRetryRequiresCond     = errors.New("retry_on_failure can only be enabled when condition is set")
)

type Config struct {
	// QueueSettings use the exporterhelper sending_queue to move the queue to the connector to avoid data being stuck
	// in the queue of an unhealthy exporter
	QueueSettings configoptional.Optional[exporterhelper.QueueBatchConfig] `mapstructure:"sending_queue"`

	// RetrySettings retries errors that do not match Condition on the current priority level
	// instead of failing over. It can only be enabled when Condition is set.
	RetrySettings configretry.BackOffConfig `mapstructure:"retry_on_failure"`

	// PipelinePriority is the list of pipeline level priorities in a 1 - n configuration, multiple pipelines can
	// sit at a single priority level and will be routed in a fanout. If any pipeline at a level fails, the
	// level is considered unhealthy
	PipelinePriority [][]pipeline.ID `mapstructure:"priority_levels"`

	// RetryInterval is the frequency at which the pipeline levels will attempt to recover by going over
	// all levels below the current
	RetryInterval time.Duration `mapstructure:"retry_interval"`

	// Condition is an optional user-defined rule that controls which downstream
	// errors trigger failover. When omitted, all errors trigger failover.
	Condition configoptional.Optional[ConditionsConfig] `mapstructure:"condition"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Validate needs to ensure RetryInterval > # elements in PriorityList * RetryGap
func (c *Config) Validate() error {
	if len(c.PipelinePriority) == 0 {
		return errNoPipelinePriority
	}
	if c.RetryInterval <= 0 {
		return errInvalidRetryIntervals
	}
	if c.RetrySettings.Enabled && !c.Condition.HasValue() {
		return errRetryRequiresCond
	}

	return nil
}
