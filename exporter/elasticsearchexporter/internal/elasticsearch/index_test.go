// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearch

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewDataStreamIndexWithSuffix(t *testing.T) {
	assert.Equal(t, Index{
		Index: "logs-app.otel-default", Type: "logs", Dataset: "app.otel", Namespace: "default",
	}, NewDataStreamIndexWithSuffix("logs", "app", ".otel", "default"))
	assert.Equal(t, Index{
		Index: "logs-app-default", Type: "logs", Dataset: "app", Namespace: "default",
	}, NewDataStreamIndex("logs", "app", "default"))
	assert.Equal(t, Index{
		Index: "logs-app-", Type: "logs", Dataset: "app", Namespace: "",
	}, NewDataStreamIndex("logs", "app", ""))
}
