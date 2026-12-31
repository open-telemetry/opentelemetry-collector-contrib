// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package traces

import (
	"errors"
	"time"

	"github.com/spf13/pflag"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/internal/config"
	types "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/telemetrygen/pkg"
)

// Config describes the test scenario.
type Config struct {
	config.Config
	NumTraces             int
	NumChildSpans         int
	PropagateContext      bool
	StatusCode            string
	NumSpanLinks          int
	NumChildSpanVariation int
	SpanDurationVariation bool
	SpanNameRandomization bool
	ErrorSpanPercentage   float32

	SpanDuration time.Duration
}

func NewConfig() *Config {
	cfg := &Config{}
	cfg.SetDefaults()
	return cfg
}

// Flags registers config flags.
func (c *Config) Flags(fs *pflag.FlagSet) {
	c.CommonFlags(fs)

	fs.StringVar(&c.HTTPPath, "otlp-http-url-path", c.HTTPPath, "Which URL path to write to")

	fs.IntVar(&c.NumTraces, "traces", c.NumTraces, "Number of traces to generate in each worker (ignored if duration is provided)")
	fs.IntVar(&c.NumChildSpans, "child-spans", c.NumChildSpans, "Number of child spans to generate for each trace")
	fs.BoolVar(&c.PropagateContext, "marshal", c.PropagateContext, "Whether to marshal trace context via HTTP headers")
	fs.StringVar(&c.StatusCode, "status-code", c.StatusCode, "Status code to use for the spans, one of (Unset, Error, Ok) or the equivalent integer (0,1,2)")
	fs.IntVar(&c.NumSpanLinks, "span-links", c.NumSpanLinks, "Number of span links to generate for each span")
	fs.DurationVar(&c.SpanDuration, "span-duration", c.SpanDuration, "The duration of each generated span.")
	fs.IntVar(&c.NumChildSpanVariation, "child-span-variation", c.NumChildSpanVariation, "Randomize number of child spans in the range [child-spans-n, child-spans+n]; each trace gets at least one child span")
	fs.BoolVar(&c.SpanNameRandomization, "span-name-rand", c.SpanNameRandomization, "Randomize the span name by appending a random hex digit (0-f) to bound span name cardinality")
	fs.BoolVar(&c.SpanDurationVariation, "span-duration-rand", c.SpanDurationVariation, "Uniformly randomize the span duration in the range [0, span-duration]")
	fs.Float32Var(&c.ErrorSpanPercentage, "error-span-percentage", c.ErrorSpanPercentage, "Percentage of spans marked as error")
}

// SetDefaults sets the default values for the configuration
// This is called before parsing the command line flags and when
// calling NewConfig()
func (c *Config) SetDefaults() {
	c.Config.SetDefaults()
	c.HTTPPath = "/v1/traces"
	c.Rate = 1
	c.TotalDuration = types.DurationWithInf(0)
	c.NumChildSpans = 1
	c.PropagateContext = false
	c.StatusCode = "0"
	c.NumSpanLinks = 0
	c.SpanDuration = 123 * time.Microsecond
	c.SpanDurationVariation = false
	c.SpanNameRandomization = false
	c.NumChildSpanVariation = 0
	c.ErrorSpanPercentage = 0
}

// Validate validates the test scenario parameters.
func (c *Config) Validate() error {
	if c.TotalDuration.Duration() <= 0 && c.NumTraces <= 0 && !c.TotalDuration.IsInf() {
		return errors.New("either `traces` or `duration` must be greater than 0")
	}

	if c.NumChildSpanVariation < 0 || c.NumChildSpanVariation > max(c.NumChildSpans-1, 0) {
		return errors.New("`span-variation` must be between 0 and `child-spans`-1 so that each trace has at least one child span")
	}

	if c.ErrorSpanPercentage < 0 || c.ErrorSpanPercentage > 100 {
		return errors.New("`error-span-percentage` must be between 0 and 100")
	}

	if err := c.ValidateBatch(); err != nil {
		return err
	}

	return nil
}
