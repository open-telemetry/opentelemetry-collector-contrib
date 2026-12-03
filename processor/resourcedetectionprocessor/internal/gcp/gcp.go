// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build (!remove_all_resourcedetection_detectors || enable_detector_gcp) && !omit_detector_gcp

package gcp // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/gcp"

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/processor"
	gcpdetector "go.opentelemetry.io/contrib/detectors/gcp"
	sdkresource "go.opentelemetry.io/otel/sdk/resource"
	conventions "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/gcp/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal/sdkbridge"
)

const gceLabelPrefix = "gcp.gce.instance.labels."

// newResourceDetector is overridden in tests to substitute a fake SDK detector.
var newResourceDetector = func(gkeHostName, gkeHostType bool, labelKeyFilter func(string) bool) sdkresource.Detector {
	var opts []gcpdetector.Option
	if gkeHostName {
		opts = append(opts, gcpdetector.WithGKEHostName())
	}
	if gkeHostType {
		opts = append(opts, gcpdetector.WithGKEHostType())
	}
	if labelKeyFilter != nil {
		opts = append(opts, gcpdetector.WithGCEInstanceLabelKeyFilter(labelKeyFilter))
	}
	return gcpdetector.NewDetectorWithOptions(opts...)
}

var _ internal.Detector = (*detector)(nil)

// NewDetector returns a detector which can detect resource attributes on:
// * Google Compute Engine (GCE).
// * Google Kubernetes Engine (GKE).
// * Google App Engine (GAE).
// * Cloud Run (services, jobs, worker pools, instances).
// * Cloud Functions.
// * Bare Metal Solution (BMS).
func NewDetector(set processor.Settings, dcfg internal.DetectorConfig, failOnMissingMetadata bool) (internal.Detector, error) {
	cfg := dcfg.(Config)

	labelKeyRegexes, err := compileLabelRegexes(cfg)
	if err != nil {
		return nil, err
	}

	var labelKeyFilter func(string) bool
	if len(labelKeyRegexes) > 0 {
		labelKeyFilter = func(key string) bool {
			return regexArrayMatch(labelKeyRegexes, key)
		}
	}

	gkeHostName := cfg.ResourceAttributes.HostName.Enabled
	gkeHostType := cfg.ResourceAttributes.HostType.Enabled

	return &detector{
		detector:              newResourceDetector(gkeHostName, gkeHostType, labelKeyFilter),
		logger:                set.Logger,
		resourceAttributes:    cfg.ResourceAttributes,
		failOnMissingMetadata: failOnMissingMetadata,
		gkeHostName:           gkeHostName,
		gkeHostType:           gkeHostType,
		hasLabels:             labelKeyFilter != nil,
	}, nil
}

type detector struct {
	detector              sdkresource.Detector
	logger                *zap.Logger
	resourceAttributes    metadata.ResourceAttributesConfig
	failOnMissingMetadata bool
	gkeHostName           bool
	gkeHostType           bool
	hasLabels             bool
}

// errRecorder keeps the error that sdkbridge.Detect drops for partial resources.
type errRecorder struct {
	sdkresource.Detector
	err error
}

func (r *errRecorder) Detect(ctx context.Context) (*sdkresource.Resource, error) {
	res, err := r.Detector.Detect(ctx)
	r.err = err
	return res, err
}

func (d *detector) Detect(ctx context.Context) (pcommon.Resource, string, error) {
	rec := &errRecorder{Detector: d.detector}
	res, schemaURL, err := sdkbridge.Detect(ctx, rec)
	if err != nil {
		d.logger.Debug("GCP metadata unavailable", zap.Error(err))
		if d.failOnMissingMetadata {
			return pcommon.NewResource(), "", fmt.Errorf("gcp metadata unavailable: %w", err)
		}
		return pcommon.NewResource(), "", nil
	}

	// The upstream SDK joins all attribute-level failures into ErrPartialResource,
	// including both required metadata failures (for example when metadata.google.internal
	// resolves via DNS during node startup while the metadata server returns 503, leaving
	// only cloud.provider="gcp") and fallible attributes (GKE host.name under Workload
	// Identity, GKE host.type, or GCE instance labels without compute.instances.get).
	if rec.err != nil {
		if d.failOnMissingMetadata && d.isPartialErrorFatal(res.Attributes()) {
			return pcommon.NewResource(), "", fmt.Errorf("gcp metadata unavailable: %w", rec.err)
		}
		d.logger.Debug("GCP metadata incomplete", zap.Error(rec.err))
	}

	// The SDK detector reports an empty resource (or nil) and no error when not running
	// on GCP or when the metadata service probe returns false.
	if res.Attributes().Len() == 0 {
		d.logger.Debug("GCP detector: metadata unavailable or not running on a GCP environment")
		if d.failOnMissingMetadata {
			return pcommon.NewResource(), "", errors.New("gcp metadata unavailable")
		}
		return pcommon.NewResource(), "", nil
	}

	attrs := res.Attributes()
	if platform, ok := attrs.Get(string(conventions.CloudPlatformKey)); ok {
		switch platform.Str() {
		case conventions.CloudPlatformGCPBareMetalSolution.Value.AsString():
			// Preserve the collector's historical BMS host.name behavior until the
			// processor.resourcedetection.gcp.bmsHostID feature gate is enabled.
			if !metadata.ProcessorResourcedetectionGcpBmsHostIDFeatureGate.IsEnabled() {
				if id, hasID := attrs.Get(string(conventions.HostIDKey)); hasID {
					attrs.PutStr(string(conventions.HostNameKey), id.Str())
					attrs.Remove(string(conventions.HostIDKey))
				}
			}
		case conventions.CloudPlatformGCPKubernetesEngine.Value.AsString():
			// The upstream SDK only emits cloud.availability_zone on zonal GKE clusters;
			// derive cloud.region from the zone until the SDK reports it directly.
			if _, hasRegion := attrs.Get(string(conventions.CloudRegionKey)); !hasRegion {
				if zone, hasZone := attrs.Get(string(conventions.CloudAvailabilityZoneKey)); hasZone {
					if idx := strings.LastIndex(zone.Str(), "-"); idx > 0 {
						attrs.PutStr(string(conventions.CloudRegionKey), zone.Str()[:idx])
					}
				}
			}
		}
	}

	// RemoveDisabledAttributes drops undeclared keys, so dynamic GCE instance label
	// attributes are saved and restored after it.
	labels := pcommon.NewMap()
	for k, v := range attrs.All() {
		if strings.HasPrefix(k, gceLabelPrefix) {
			v.CopyTo(labels.PutEmpty(k))
		}
	}

	sdkbridge.RemoveDisabledAttributes(res, d.resourceAttributes)

	for k, v := range labels.All() {
		v.CopyTo(res.Attributes().PutEmpty(k))
	}

	return res, schemaURL, nil
}

// isPartialErrorFatal reports whether a partial-resource error from the upstream SDK
// should fail detection when fail_on_missing_metadata is enabled. It must be called
// on the unfiltered resource before compatibility rewrites and RemoveDisabledAttributes.
func (d *detector) isPartialErrorFatal(attrs pcommon.Map) bool {
	platform, ok := attrs.Get(string(conventions.CloudPlatformKey))
	if !ok {
		return true
	}
	switch platform.Str() {
	case conventions.CloudPlatformGCPKubernetesEngine.Value.AsString():
		if !hasAttrs(attrs,
			string(conventions.CloudAccountIDKey),
			string(conventions.K8SClusterNameKey),
			string(conventions.HostIDKey),
		) {
			return true
		}
		_, hasZone := attrs.Get(string(conventions.CloudAvailabilityZoneKey))
		_, hasRegion := attrs.Get(string(conventions.CloudRegionKey))
		if !hasZone && !hasRegion {
			return true
		}
		// Only tolerate partial errors on GKE when an enabled fallible attribute
		// (host.name under Workload Identity or host.type via Compute API) is missing.
		_, hasHostName := attrs.Get(string(conventions.HostNameKey))
		_, hasHostType := attrs.Get(string(conventions.HostTypeKey))
		if (d.gkeHostName && !hasHostName) || (d.gkeHostType && !hasHostType) {
			return false
		}
		return true
	case conventions.CloudPlatformGCPComputeEngine.Value.AsString():
		if !d.hasLabels {
			return true
		}
		return !hasAttrs(attrs,
			string(conventions.CloudAccountIDKey),
			string(conventions.CloudAvailabilityZoneKey),
			string(conventions.CloudRegionKey),
			string(conventions.HostTypeKey),
			string(conventions.HostIDKey),
			string(conventions.HostNameKey),
			string(conventions.GCPGCEInstanceNameKey),
			string(conventions.GCPGCEInstanceHostnameKey),
		)
	default:
		return true
	}
}

func hasAttrs(attrs pcommon.Map, keys ...string) bool {
	for _, k := range keys {
		if _, ok := attrs.Get(k); !ok {
			return false
		}
	}
	return true
}

func compileLabelRegexes(cfg Config) ([]*regexp.Regexp, error) {
	rs := make([]*regexp.Regexp, len(cfg.Labels))
	for i, pat := range cfg.Labels {
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, err
		}
		rs[i] = re
	}
	return rs, nil
}

func regexArrayMatch(arr []*regexp.Regexp, val string) bool {
	for _, r := range arr {
		if r.MatchString(val) {
			return true
		}
	}
	return false
}
