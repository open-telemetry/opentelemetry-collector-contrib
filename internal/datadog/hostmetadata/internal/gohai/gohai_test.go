// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0
//
// Unless explicitly stated otherwise all files in this repository are licensed
// under the Apache License Version 2.0.
// This product includes software developed at Datadog (https://www.datadoghq.com/).
// Copyright 2016-present Datadog, Inc.

//go:build !(windows && arm64)

package gohai

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestGetPayload(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	gohai := NewPayload(zap.New(core))
	assert.NotNil(t, gohai.Gohai.Gohai.CPU)
	assert.NotPanics(t, func() { gohai.CPU() })
	// gohai stops df after 2 seconds, which a busy runner can exceed
	if failed := logs.FilterMessage("Failed to retrieve filesystem metadata").All(); len(failed) > 0 {
		t.Log("filesystem metadata not collected:", failed[0].ContextMap()["error"])
		assert.Nil(t, gohai.Gohai.Gohai.FileSystem)
	} else {
		assert.NotNil(t, gohai.Gohai.Gohai.FileSystem)
	}
	assert.NotNil(t, gohai.Gohai.Gohai.Memory)
	assert.NotNil(t, gohai.Gohai.Gohai.Network)
	assert.NotPanics(t, func() { gohai.Network() })
	assert.NotNil(t, gohai.Gohai.Gohai.Platform)
	assert.NotPanics(t, func() { gohai.Platform() })
}
