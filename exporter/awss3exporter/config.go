// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awss3exporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/awss3exporter"

import (
	"errors"
	"fmt"
	"strings"
	"time"

	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/config/configretry"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.uber.org/multierr"
)

const (
	DefaultRetryMode        = "standard"
	DefaultRetryMaxAttempts = 3
	DefaultRetryMaxBackoff  = 20 * time.Second
)

// S3UploaderConfig contains aws s3 uploader related config to controls things
// like bucket, prefix, batching, connections, retries, etc.
type S3UploaderConfig struct {
	AccessKey configopaque.String `mapstructure:"access_key"`
	SecretKey configopaque.String `mapstructure:"secret_key"`

	Region string `mapstructure:"region"`
	// S3Bucket is the bucket name to be uploaded to.
	S3Bucket string `mapstructure:"s3_bucket"`
	// S3BasePrefix is the root key (directory) prefix used to write the file.
	S3BasePrefix string `mapstructure:"s3_base_prefix"`
	// S3Prefix is the key (directory) prefix to write to inside the bucket. Appended to S3BasePrefix if provided.
	S3Prefix string `mapstructure:"s3_prefix"`
	// S3PartitionFormat is used to provide the rollup on how data is written. Uses [strftime](https://www.man7.org/linux/man-pages/man3/strftime.3.html) formatting.
	S3PartitionFormat string `mapstructure:"s3_partition_format"`
	// S3PartitionTimezone is used to provide timezone for partition time. Defaults to Local timezone.
	S3PartitionTimezone string `mapstructure:"s3_partition_timezone"`
	// FilePrefix is the filename prefix used for the file to avoid any potential collisions.
	FilePrefix string `mapstructure:"file_prefix"`
	// Endpoint is the URL used for communicated with S3.
	Endpoint string `mapstructure:"endpoint"`
	// RoleArn is the role policy to use when interacting with S3
	RoleArn string `mapstructure:"role_arn"`
	// S3ForcePathStyle sets the value for force path style.
	S3ForcePathStyle bool `mapstructure:"s3_force_path_style"`
	// DisableSLL forces communication to happen via HTTP instead of HTTPS.
	DisableSSL bool `mapstructure:"disable_ssl"`
	// ACL is the canned ACL to use when uploading objects.
	ACL string `mapstructure:"acl"`

	StorageClass string `mapstructure:"storage_class"`
	// SSE is the server-side encryption algorithm sent in the x-amz-server-side-encryption header.
	// Valid values are "AES256", "aws:kms" and "aws:kms:dsse". Unset sends no header.
	SSE string `mapstructure:"sse"`
	// SSEKMSKeyID is the KMS key ID, ARN or alias sent in the x-amz-server-side-encryption-aws-kms-key-id header.
	// Requires SSE to be "aws:kms" or "aws:kms:dsse".
	SSEKMSKeyID string `mapstructure:"sse_kms_key_id"`
	// Compression sets the algorithm used before uploading to S3.
	// Supported values are gzip, zstd, zlib, deflate, snappy, x-snappy-framed, lz4, and none.
	Compression configcompression.Type `mapstructure:"compression"`
	// CompressionSettings configures the selected compression algorithm.
	CompressionSettings configcompression.CompressionParams `mapstructure:"compression_settings,omitempty"`

	// RetryMode specifies the retry mode for S3 client, default is "standard".
	// Valid values are: "standard", "adaptive", or "nop".
	// "nop" will disable retry by setting the retryer to aws.NopRetryer.
	RetryMode string `mapstructure:"retry_mode"`
	// RetryMaxAttempts specifies the maximum number of attempts for S3 client.
	// Default is 3 (SDK default).
	RetryMaxAttempts int `mapstructure:"retry_max_attempts"`
	// RetryMaxBackoff specifies the maximum backoff delay for S3 client.
	// Default is 20 seconds (SDK default).
	RetryMaxBackoff time.Duration `mapstructure:"retry_max_backoff"`

	// UniqueKeyFuncName specifies a function to use for generating a unique string as part of the S3 key.
	// If unspecified, a default function will be used that generates a random string.
	// Valid values are: "uuidv7"
	UniqueKeyFuncName string `mapstructure:"unique_key_func_name"`
}

type MarshalerType string

const (
	OtlpProtobuf MarshalerType = "otlp_proto"
	OtlpJSON     MarshalerType = "otlp_json"
	SumoIC       MarshalerType = "sumo_ic"
	Body         MarshalerType = "body"
)

// ResourceAttrsToS3 defines the mapping of S3 uploading configuration values to resource attribute values.
type ResourceAttrsToS3 struct {
	// S3Bucket indicates the mapping of the bucket name used for uploading to a specific resource attribute value.
	S3Bucket string `mapstructure:"s3_bucket"`
	// S3Prefix indicates the mapping of the key (directory) prefix used for writing into the bucket to a specific resource attribute value.
	S3Prefix string `mapstructure:"s3_prefix"`
	// prevent unkeyed literal initialization
	_ struct{}
}

// Config contains the main configuration options for the s3 exporter
type Config struct {
	BackOffConfig configretry.BackOffConfig `mapstructure:"retry_on_failure"`

	QueueSettings   configoptional.Optional[exporterhelper.QueueBatchConfig] `mapstructure:"sending_queue"`
	TimeoutSettings exporterhelper.TimeoutConfig                             `mapstructure:",squash"` // squash ensures fields are correctly decoded in embedded struct.
	S3Uploader      S3UploaderConfig                                         `mapstructure:"s3uploader"`
	MarshalerName   MarshalerType                                            `mapstructure:"marshaler"`

	// Encoding to apply. If present, overrides the marshaler configuration option.
	Encoding              *component.ID     `mapstructure:"encoding"`
	EncodingFileExtension string            `mapstructure:"encoding_file_extension"`
	ResourceAttrsToS3     ResourceAttrsToS3 `mapstructure:"resource_attrs_to_s3"`
}

func (c *Config) Validate() error {
	var errs error

	validStorageClasses := make(map[s3types.StorageClass]bool)
	for _, sc := range s3types.StorageClassStandard.Values() {
		validStorageClasses[sc] = true
	}

	validACLs := make(map[s3types.ObjectCannedACL]bool)
	for _, acl := range s3types.ObjectCannedACLPrivate.Values() {
		validACLs[acl] = true
	}

	validSSEs := make(map[s3types.ServerSideEncryption]bool)
	for _, sse := range s3types.ServerSideEncryptionAes256.Values() {
		validSSEs[sse] = true
	}

	validUniqueKeyFuncs := map[string]bool{
		"uuidv7": true,
	}

	if c.S3Uploader.Region == "" {
		errs = multierr.Append(errs, errors.New("region is required"))
	}
	if c.S3Uploader.S3Bucket == "" && c.S3Uploader.Endpoint == "" {
		errs = multierr.Append(errs, errors.New("bucket or endpoint is required"))
	}

	if !validStorageClasses[s3types.StorageClass(c.S3Uploader.StorageClass)] {
		errs = multierr.Append(errs, errors.New("invalid StorageClass"))
	}

	if c.S3Uploader.ACL != "" && !validACLs[s3types.ObjectCannedACL(c.S3Uploader.ACL)] {
		errs = multierr.Append(errs, errors.New("invalid ACL"))
	}

	if c.S3Uploader.SSE != "" && !validSSEs[s3types.ServerSideEncryption(c.S3Uploader.SSE)] {
		errs = multierr.Append(errs, errors.New("invalid SSE"))
	}

	if c.S3Uploader.SSEKMSKeyID != "" &&
		c.S3Uploader.SSE != string(s3types.ServerSideEncryptionAwsKms) &&
		c.S3Uploader.SSE != string(s3types.ServerSideEncryptionAwsKmsDsse) {
		errs = multierr.Append(errs, errors.New("sse_kms_key_id requires sse to be aws:kms or aws:kms:dsse"))
	}

	if err := c.S3Uploader.Compression.ValidateParams(c.S3Uploader.CompressionSettings); err != nil {
		errs = multierr.Append(errs, fmt.Errorf("invalid compression settings: %w", err))
	}

	if c.S3Uploader.RetryMode != "nop" && c.S3Uploader.RetryMode != "standard" && c.S3Uploader.RetryMode != "adaptive" {
		errs = multierr.Append(errs, errors.New("invalid retry mode, must be either 'standard', 'adaptive' or 'nop'"))
	}

	if c.S3Uploader.UniqueKeyFuncName != "" && !validUniqueKeyFuncs[c.S3Uploader.UniqueKeyFuncName] {
		errs = multierr.Append(errs, errors.New("invalid UniqueKeyFuncName"))
	}

	if (c.S3Uploader.AccessKey == "") != (c.S3Uploader.SecretKey == "") {
		errs = multierr.Append(errs, errors.New("both access_key and secret_key must either be set together or left empty"))
	} else if c.S3Uploader.AccessKey != "" && c.S3Uploader.RoleArn != "" {
		errs = multierr.Append(errs, errors.New("cannot use both static credentials (access_key/secret_key) and role_arn"))
	}

	errs = multierr.Append(errs, c.validateRoutingKeys())
	return errs
}

// validateRoutingKeys rejects resource_attrs_to_s3 keys that would be treated
// as the same partition key even though resource attributes are case-sensitive.
func (c *Config) validateRoutingKeys() error {
	var errs error
	r := c.ResourceAttrsToS3
	if r.S3Bucket != "" && r.S3Prefix != "" && r.S3Bucket != r.S3Prefix && strings.EqualFold(r.S3Bucket, r.S3Prefix) {
		errs = multierr.Append(errs, fmt.Errorf(
			"resource_attrs_to_s3: s3_bucket %q and s3_prefix %q must not differ only in case", r.S3Bucket, r.S3Prefix,
		))
	}

	if !c.QueueSettings.HasValue() || !c.QueueSettings.Get().Batch.HasValue() {
		return errs
	}
	metadataKeys := c.QueueSettings.Get().Batch.Get().Partition.MetadataKeys
	for _, routingKey := range r.routingKeys() {
		for _, mk := range metadataKeys {
			if routingKey != mk && strings.EqualFold(routingKey, mk) {
				errs = multierr.Append(errs, fmt.Errorf(
					"resource_attrs_to_s3 key %q conflicts with sending_queue::batch::partition::metadata_keys entry %q: they differ only in case", routingKey, mk,
				))
			}
		}
	}
	return errs
}
