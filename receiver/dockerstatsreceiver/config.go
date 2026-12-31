// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dockerstatsreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/dockerstatsreceiver"

import (
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/scraper/scraperhelper"
	"go.opentelemetry.io/collector/strmatch"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/docker"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/dockerstatsreceiver/internal/metadata"
)

var _ component.Config = (*Config)(nil)

type Config struct {
	Config docker.Config `mapstructure:",squash"`

	ControllerConfig scraperhelper.ControllerConfig `mapstructure:",squash"`

	// FailOnStartupError controls whether the receiver fails to start
	// when the Docker daemon is unreachable.
	// When false, the receiver retries loading containers during scrapes.
	FailOnStartupError bool `mapstructure:"fail_on_startup_error"`

	// A mapping of container label names to MetricDescriptor label keys.
	// The corresponding container label value will become the DataPoint label value
	// for the mapped name.  E.g. `io.kubernetes.container.name: container_spec_name`
	// would result in a MetricDescriptor label called `container_spec_name` whose
	// Metric DataPoints have the value of the `io.kubernetes.container.name` container label.
	//
	// Deprecated: Use ContainerLabelsToResourceAttributes, which records labels as
	// `container.label.<key>` resource attributes per the semantic conventions.
	ContainerLabelsToMetricLabels map[string]string `mapstructure:"container_labels_to_metric_labels"`

	// ContainerLabelsToResourceAttributes selects container labels to record as
	// resource attributes. A label is recorded if its key matches any of the
	// filters. Matching labels are recorded as `container.label.<key>`, following
	// the container resource semantic conventions.
	ContainerLabelsToResourceAttributes []strmatch.Config `mapstructure:"container_labels_to_resource_attributes"`

	// A mapping of container environment variable names to MetricDescriptor label
	// keys.  The corresponding env var values become the DataPoint label value.
	// E.g. `APP_VERSION: version` would result MetricDescriptors having a label
	// key called `version` whose DataPoint label values are the value of the
	// `APP_VERSION` environment variable configured for that particular container, if
	// present.
	EnvVarsToMetricLabels map[string]string `mapstructure:"env_vars_to_metric_labels"`

	// MetricsBuilderConfig config. Enable or disable stats by name.
	MetricsBuilderConfig metadata.MetricsBuilderConfig `mapstructure:",squash"`
}

func (config Config) Validate() error {
	if config.Config.DockerAPIVersion != "" {
		if err := docker.VersionIsValidAndGTE(config.Config.DockerAPIVersion, minimumRequiredDockerAPIVersion); err != nil {
			return err
		}
	}
	return nil
}

func (config *Config) Unmarshal(conf *confmap.Conf) error {
	err := conf.Unmarshal(config)
	if err != nil {
		return err
	}

	if len(config.Config.ExcludedImages) == 0 {
		config.Config.ExcludedImages = nil
	}

	return err
}
