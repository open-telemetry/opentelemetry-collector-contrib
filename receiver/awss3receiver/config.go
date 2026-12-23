// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awss3receiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/awss3receiver"

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.uber.org/multierr"
)

// S3DownloaderConfig contains aws s3 downloader related config to controls things
// like bucket, prefix, batching, connections, retries, etc.
type S3DownloaderConfig struct {
	Region                         string `mapstructure:"region"`
	S3Bucket                       string `mapstructure:"s3_bucket"`
	S3Prefix                       string `mapstructure:"s3_prefix"`
	S3PartitionFormat              string `mapstructure:"s3_partition_format"`
	S3PartitionTimezone            string `mapstructure:"s3_partition_timezone"`
	FilePrefix                     string `mapstructure:"file_prefix"`
	FilePrefixIncludeTelemetryType bool   `mapstructure:"file_prefix_include_telemetry_type"`
	Endpoint                       string `mapstructure:"endpoint"`
	EndpointPartitionID            string `mapstructure:"endpoint_partition_id"`
	S3ForcePathStyle               bool   `mapstructure:"s3_force_path_style"`
	TagObjectAfterIngestion        bool   `mapstructure:"tag_object_after_ingestion"`
	SkipIngestingTaggedObjects     bool   `mapstructure:"skip_ingesting_tagged_objects"`
	// Decompression sets the algorithm used to decompress objects whose key does not
	// end with a recognized compression suffix (`.gz` or `.zst`).
	// Valid values are: `gzip`, `zstd`, `none` or no value set.
	Decompression configcompression.Type `mapstructure:"decompression"`
	// MaxUnmarshalSize limits the decompressed bytes buffered by non-streaming decoders.
	// Zero uses the default of 256 MiB. Streaming decoders are not subject to this limit.
	MaxUnmarshalSize int64 `mapstructure:"max_unmarshal_size"`
}

// SQSConfig holds SQS queue configuration for receiving object change notifications.
type SQSConfig struct {
	// QueueURL is the URL of the SQS queue to receive S3 notifications.
	QueueURL string `mapstructure:"queue_url"`
	// Region specifies the AWS region of the SQS queue.
	Region string `mapstructure:"region"`
	// Endpoint is the optional custom endpoint for SQS (useful for testing).
	Endpoint string `mapstructure:"endpoint"`
	// WaitTimeSeconds specifies the duration (in seconds) for long polling SQS messages.
	// Maximum is 20 seconds. Default is 20 seconds.
	WaitTimeSeconds *int64 `mapstructure:"wait_time_seconds"`
	// MaxNumberOfMessages specifies the maximum number of messages to receive in a single poll.
	// Valid values: 1-10. Default is 10.
	MaxNumberOfMessages *int64 `mapstructure:"max_number_of_messages"`
	// ClientConcurrency is the number of independent SQS polling workers.
	// Each worker processes one object at a time. Must be positive. Default is 1.
	ClientConcurrency *int `mapstructure:"client_concurrency"`
	// VisibilityTimeoutSeconds sets and renews message visibility while messages
	// are waiting or processing. Valid values: 1-43200. When unset, the queue's
	// visibility timeout is used without renewal.
	VisibilityTimeoutSeconds *int64 `mapstructure:"visibility_timeout_seconds"`
}

// PollConfig holds configuration for continuous polling mode.
type PollConfig struct {
	// Interval specifies the duration between polling cycles.
	Interval time.Duration `mapstructure:"interval"`
	// Lookback specifies the duration to look back from current wall-clock time on each polling pass.
	// Defaults to Interval if not specified (or set to 0).
	Lookback time.Duration `mapstructure:"lookback"`
}

// Notifications groups optional notification sources.
type Notifications struct {
	OpAMP *component.ID `mapstructure:"opampextension"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Encoding defines the encoding configuration for the file receiver.
type Encoding struct {
	Extension component.ID `mapstructure:"extension"`
	Suffix    string       `mapstructure:"suffix"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// Config defines the configuration for the file receiver.
type Config struct {
	S3Downloader  S3DownloaderConfig `mapstructure:"s3downloader"`
	StartTime     string             `mapstructure:"starttime"`
	EndTime       string             `mapstructure:"endtime"`
	Encodings     []Encoding         `mapstructure:"encodings"`
	Notifications Notifications      `mapstructure:"notifications"`
	// SQS configures receiving S3 object change notifications via an SQS queue.
	SQS *SQSConfig `mapstructure:"sqs"`
	// Poll configures continuous polling mode for time-partitioned S3 storage.
	Poll *PollConfig `mapstructure:"poll"`
}

const (
	s3PartitionFormatDefault = "year=%Y/month=%m/day=%d/hour=%H/minute=%M"
	defaultMaxUnmarshalSize  = 256 * 1024 * 1024
)

func createDefaultConfig() component.Config {
	return &Config{
		S3Downloader: S3DownloaderConfig{
			Region:                         "us-east-1",
			S3PartitionFormat:              s3PartitionFormatDefault,
			FilePrefixIncludeTelemetryType: true,
			EndpointPartitionID:            "aws",
			MaxUnmarshalSize:               defaultMaxUnmarshalSize,
		},
	}
}

func (c Config) Validate() error {
	var errs error
	if c.S3Downloader.MaxUnmarshalSize < 0 || c.S3Downloader.MaxUnmarshalSize == math.MaxInt64 {
		errs = multierr.Append(errs, errors.New("s3downloader.max_unmarshal_size must be between 0 and 9223372036854775806"))
	}
	if c.S3Downloader.S3Bucket == "" {
		errs = multierr.Append(errs, errors.New("bucket is required"))
	}

	// Check for valid operating mode configuration
	hasStartTime := c.StartTime != ""
	hasEndTime := c.EndTime != ""
	hasSQS := c.SQS != nil
	hasPoll := c.Poll != nil

	if !hasStartTime && !hasEndTime && !hasSQS && !hasPoll {
		errs = multierr.Append(errs, errors.New("either starttime/endtime, sqs, or poll configuration must be provided"))
	}

	if hasPoll {
		if c.Poll.Interval <= 0 {
			errs = multierr.Append(errs, errors.New("poll.interval must be positive"))
		}
		if c.Poll.Lookback < 0 {
			errs = multierr.Append(errs, errors.New("poll.lookback cannot be negative"))
		}
		if hasSQS {
			errs = multierr.Append(errs, errors.New("poll and sqs configuration cannot be used together"))
		}
		if hasEndTime {
			errs = multierr.Append(errs, errors.New("endtime cannot be configured when poll is enabled"))
		}
		if !c.S3Downloader.TagObjectAfterIngestion || !c.S3Downloader.SkipIngestingTaggedObjects {
			errs = multierr.Append(errs, errors.New("continuous polling requires both s3downloader.tag_object_after_ingestion and s3downloader.skip_ingesting_tagged_objects to be true"))
		}
		if hasStartTime {
			if _, err := parseTime(c.StartTime, "starttime"); err != nil {
				errs = multierr.Append(errs, err)
			}
		}
	} else {
		// If one of StartTime/EndTime is specified, the other must also be specified
		if hasStartTime && !hasEndTime {
			errs = multierr.Append(errs, errors.New("when starttime is specified, endtime is required"))
		}
		if !hasStartTime && hasEndTime {
			errs = multierr.Append(errs, errors.New("when endtime is specified, starttime is required"))
		}

		// StartTime and SQS cannot be specified together
		if hasStartTime && hasSQS {
			errs = multierr.Append(errs, errors.New("starttime/endtime and sqs configuration cannot be used together"))
		}

		// Validate StartTime format if specified
		if hasStartTime {
			if _, err := parseTime(c.StartTime, "starttime"); err != nil {
				errs = multierr.Append(errs, err)
			}
		}
		// Validate EndTime format if specified
		if hasEndTime {
			if _, err := parseTime(c.EndTime, "endtime"); err != nil {
				errs = multierr.Append(errs, err)
			}
		}
	}

	if c.S3Downloader.Decompression.IsCompressed() &&
		c.S3Downloader.Decompression != configcompression.TypeGzip &&
		c.S3Downloader.Decompression != configcompression.TypeZstd {
		errs = multierr.Append(errs, fmt.Errorf("unsupported decompression type %q, valid values are: gzip, zstd, none", c.S3Downloader.Decompression))
	}

	// Validate SQS notifications if configured
	if c.SQS != nil {
		if c.SQS.QueueURL == "" {
			errs = multierr.Append(errs, errors.New("sqs.queue_url is required"))
		}
		if c.SQS.Region == "" {
			errs = multierr.Append(errs, errors.New("sqs.region is required"))
		}
		// Validate wait time seconds
		if c.SQS.WaitTimeSeconds != nil && (*c.SQS.WaitTimeSeconds < 0 || *c.SQS.WaitTimeSeconds > 20) {
			errs = multierr.Append(errs, errors.New("sqs.wait_time_seconds must be between 0 and 20"))
		}
		if c.SQS.ClientConcurrency != nil && *c.SQS.ClientConcurrency < 1 {
			errs = multierr.Append(errs, errors.New("sqs.client_concurrency must be positive"))
		}
		// Validate max number of messages
		if c.SQS.MaxNumberOfMessages != nil && (*c.SQS.MaxNumberOfMessages < 1 || *c.SQS.MaxNumberOfMessages > 10) {
			errs = multierr.Append(errs, errors.New("sqs.max_number_of_messages must be between 1 and 10"))
		}
		if c.SQS.VisibilityTimeoutSeconds != nil && (*c.SQS.VisibilityTimeoutSeconds < 1 || *c.SQS.VisibilityTimeoutSeconds > 43200) {
			errs = multierr.Append(errs, errors.New("sqs.visibility_timeout_seconds must be between 1 and 43200"))
		}
	}
	return errs
}

func parseTime(timeStr, configName string) (time.Time, error) {
	layouts := []string{time.RFC3339, "2006-01-02 15:04", time.DateOnly}

	for _, layout := range layouts {
		if t, err := time.Parse(layout, timeStr); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unable to parse %s (%s), accepted formats: %s", configName, timeStr, strings.Join(layouts, ", "))
}
