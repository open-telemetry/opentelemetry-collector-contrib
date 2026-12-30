// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package remotetapprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/processor/processortest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent"
	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/remotetapprocessor/internal/metadata"
)

func TestNewFactory(t *testing.T) {
	factory := NewFactory()
	assert.Equal(t, metadata.Type, factory.Type())
	config := factory.CreateDefaultConfig()
	assert.NotNil(t, config)
}

func TestUnexpectedSharedProcessor(t *testing.T) {
	original := processors
	processors = sharedcomponent.NewSharedComponents()
	t.Cleanup(func() { processors = original })
	cfg := NewFactory().CreateDefaultConfig()
	processors.GetOrAdd(cfg, func() component.Component { return (*wsprocessor)(nil) })

	_, _, err := getOrCreateProcessor(processortest.NewNopSettings(NewFactory().Type()), cfg)
	assert.ErrorContains(t, err, "unexpected shared")
}
