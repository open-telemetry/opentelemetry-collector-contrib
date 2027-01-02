// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build (!remove_all_resourcedetection_detectors || enable_detector_heroku) && !omit_detector_heroku

package heroku

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor/internal"
)

func TestDetectTrue(t *testing.T) {
	t.Setenv("HEROKU_DYNO_ID", "foo")
	t.Setenv("HEROKU_APP_ID", "appid")
	t.Setenv("HEROKU_APP_NAME", "appname")
	t.Setenv("HEROKU_RELEASE_CREATED_AT", "createdat")
	t.Setenv("HEROKU_RELEASE_VERSION", "v1")
	t.Setenv("HEROKU_SLUG_COMMIT", "23456")

	detector, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
	require.NoError(t, err)
	res, schemaURL, err := detector.Detect(t.Context())
	assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"heroku.app.id":                     "appid",
		"service.name":                      "appname",
		"service.instance.id":               "foo",
		"heroku.release.commit":             "23456",
		"heroku.release.creation_timestamp": "createdat",
		"service.version":                   "v1",
		"cloud.provider":                    "heroku",
	},
		res.Attributes().AsRaw())
}

func TestDetectTruePartial(t *testing.T) {
	t.Setenv("HEROKU_DYNO_ID", "foo")
	t.Setenv("HEROKU_APP_ID", "appid")
	t.Setenv("HEROKU_APP_NAME", "appname")
	t.Setenv("HEROKU_RELEASE_VERSION", "v1")

	detector, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
	require.NoError(t, err)
	res, schemaURL, err := detector.Detect(t.Context())
	assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"heroku.app.id":       "appid",
		"service.name":        "appname",
		"service.instance.id": "foo",
		"service.version":     "v1",
		"cloud.provider":      "heroku",
	},
		res.Attributes().AsRaw())
}

func TestDetectTruePartialMissingDynoId(t *testing.T) {
	t.Setenv("HEROKU_APP_ID", "appid")
	t.Setenv("HEROKU_APP_NAME", "appname")
	t.Setenv("HEROKU_RELEASE_VERSION", "v1")

	detector, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
	require.NoError(t, err)
	res, schemaURL, err := detector.Detect(t.Context())
	assert.Contains(t, schemaURL, "https://opentelemetry.io/schemas/")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"heroku.app.id":   "appid",
		"service.name":    "appname",
		"service.version": "v1",
		"cloud.provider":  "heroku",
	},
		res.Attributes().AsRaw())
}

func TestDetectDisabledAttribute(t *testing.T) {
	t.Setenv("HEROKU_DYNO_ID", "foo")
	t.Setenv("HEROKU_APP_ID", "appid")
	t.Setenv("HEROKU_APP_NAME", "appname")

	cfg := CreateDefaultConfig()
	cfg.ResourceAttributes.ServiceName.Enabled = false
	detector, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, false)
	require.NoError(t, err)
	res, _, err := detector.Detect(t.Context())
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"heroku.app.id":       "appid",
		"service.instance.id": "foo",
		"cloud.provider":      "heroku",
	},
		res.Attributes().AsRaw())
}

func TestDetectAllAttributesDisabledFailOnMissingMetadata(t *testing.T) {
	// All attributes disabled is not the same as not being on Heroku.
	t.Setenv("HEROKU_DYNO_ID", "foo")
	t.Setenv("HEROKU_APP_ID", "appid")
	t.Setenv("HEROKU_APP_NAME", "appname")

	cfg := CreateDefaultConfig()
	cfg.ResourceAttributes.CloudProvider.Enabled = false
	cfg.ResourceAttributes.HerokuAppID.Enabled = false
	cfg.ResourceAttributes.HerokuDynoID.Enabled = false
	cfg.ResourceAttributes.HerokuReleaseCommit.Enabled = false
	cfg.ResourceAttributes.HerokuReleaseCreationTimestamp.Enabled = false
	cfg.ResourceAttributes.ServiceInstanceID.Enabled = false
	cfg.ResourceAttributes.ServiceName.Enabled = false
	cfg.ResourceAttributes.ServiceVersion.Enabled = false
	detector, err := NewDetector(processortest.NewNopSettings(processortest.NopType), cfg, true)
	require.NoError(t, err)
	res, _, err := detector.Detect(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 0, res.Attributes().Len())
}

func TestDetectFalse(t *testing.T) {
	detector, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), false)
	require.NoError(t, err)
	res, schemaURL, err := detector.Detect(t.Context())
	require.NoError(t, err)
	assert.Empty(t, schemaURL)
	assert.True(t, internal.IsEmptyResource(res))
}

func TestDetectFalseFailOnMissingMetadata(t *testing.T) {
	detector, err := NewDetector(processortest.NewNopSettings(processortest.NopType), CreateDefaultConfig(), true)
	require.NoError(t, err)
	res, _, err := detector.Detect(t.Context())
	require.EqualError(t, err, "heroku metadata unavailable: HEROKU_DYNO_ID and HEROKU_APP_ID env vars not set")
	assert.True(t, internal.IsEmptyResource(res))
}
