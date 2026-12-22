// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build (!remove_all_resourcedetection_detectors || enable_detector_oraclecloud) && !omit_detector_oraclecloud

package oraclecloud // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/oraclecloud"

import (
	"context"
	"errors"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/processor"
	ocidetector "go.opentelemetry.io/contrib/detectors/oraclecloud"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	conventions "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/oraclecloud/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/sdkbridge"
)

var _ internal.Detector = (*Detector)(nil)

// newResourceDetector is overridden in tests to substitute a fake SDK detector.
var newResourceDetector = func() sdkresource.Detector {
	return ocidetector.NewResourceDetector()
}

// Detector is an Oracle Cloud metadata detector. Detection is delegated to the upstream
// SDK detector so that the attributes reported here match the ones the collector's own
// telemetry reports.
type Detector struct {
	detector              sdkresource.Detector
	logger                *zap.Logger
	resourceAttributes    metadata.ResourceAttributesConfig
	failOnMissingMetadata bool
}

// NewDetector creates a new Oracle Cloud metadata detector.
func NewDetector(p processor.Settings, dcfg internal.DetectorConfig, failOnMissingMetadata bool) (internal.Detector, error) {
	cfg := dcfg.(Config)

	return &Detector{
		detector:              newResourceDetector(),
		logger:                p.Logger,
		resourceAttributes:    cfg.ResourceAttributes,
		failOnMissingMetadata: failOnMissingMetadata,
	}, nil
}

// Detect detects Oracle Cloud metadata and returns a resource with the available attributes.
func (d *Detector) Detect(ctx context.Context) (pcommon.Resource, string, error) {
	// Detection runs unfiltered so that an empty result distinguishes an unavailable
	// metadata service or non-OCI environment from having all attributes disabled, and
	// host.id remains available for cloud.resource_id fan-out before disabled attributes
	// are removed. A partial result still came from a reachable metadata service, so the
	// bridge keeps what it did return; fail_on_missing_metadata covers an unusable
	// metadata service, not individual fields absent from its response.
	res, schemaURL, err := sdkbridge.Detect(ctx, d.detector)
	if err != nil {
		d.logger.Debug("Oracle Cloud metadata unavailable", zap.Error(err))
		if d.failOnMissingMetadata {
			return pcommon.NewResource(), "", err
		}
		return pcommon.NewResource(), "", nil
	}

	// The SDK detector reports an empty resource and no error both when the metadata
	// service is unreachable and when not running on Oracle Cloud.
	if res.Attributes().Len() == 0 {
		d.logger.Debug("Oracle Cloud detector: metadata unavailable or not running on Oracle Cloud")
		if d.failOnMissingMetadata {
			return pcommon.NewResource(), "", errors.New("oraclecloud metadata unavailable")
		}
		return pcommon.NewResource(), "", nil
	}

	// Preserve the legacy cloud.resource_id fan-out from host.id before filtering may drop host.id.
	if d.resourceAttributes.CloudResourceID.Enabled {
		attrs := res.Attributes()
		if hostID, ok := attrs.Get(string(conventions.HostIDKey)); ok {
			attrs.PutStr(string(conventions.CloudResourceIDKey), hostID.Str())
		}
	}

	sdkbridge.RemoveDisabledAttributes(res, d.resourceAttributes)
	return res, schemaURL, nil
}
