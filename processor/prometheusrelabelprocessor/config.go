// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package prometheusrelabelprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/prometheusrelabelprocessor"

import (
	"fmt"

	"github.com/prometheus/common/model"
	"github.com/prometheus/prometheus/model/relabel"
	"go.yaml.in/yaml/v2"
)

// Config defines the relabeling rules and the handling of unsupported metrics.
type Config struct {
	MetricRelabelConfigs   []map[string]any `mapstructure:"metric_relabel_configs"`
	DropUnsupportedMetrics bool             `mapstructure:"drop_unsupported_metrics"`
}

func (cfg *Config) Validate() error {
	_, err := compileRules(cfg.MetricRelabelConfigs)
	return err
}

func compileRules(config []map[string]any) ([]*relabel.Config, error) {
	if len(config) == 0 {
		return nil, nil
	}
	// Use Prometheus's YAML decoder for rule defaults and regular expressions.
	raw, err := yaml.Marshal(config)
	if err != nil {
		return nil, fmt.Errorf("metric_relabel_configs: %w", err)
	}
	var rules []*relabel.Config
	if err := yaml.UnmarshalStrict(raw, &rules); err != nil {
		return nil, fmt.Errorf("metric_relabel_configs: %w", err)
	}
	for i, rule := range rules {
		if rule == nil {
			return nil, fmt.Errorf("metric_relabel_configs: rule %d is null", i+1)
		}
		if err := rule.Validate(model.LegacyValidation); err != nil {
			return nil, fmt.Errorf("metric_relabel_configs: rule %d: %w", i+1, err)
		}
	}
	return rules, nil
}
