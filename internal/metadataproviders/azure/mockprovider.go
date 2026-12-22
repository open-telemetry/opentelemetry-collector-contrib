// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azure // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/metadataproviders/azure"

import (
	"context"
	"fmt"

	"github.com/stretchr/testify/mock"
)

type MockProvider struct {
	mock.Mock
}

func (m *MockProvider) Metadata(_ context.Context) (*ComputeMetadata, error) {
	args := m.MethodCalled("Metadata")
	arg := args.Get(0)
	cm, ok := arg.(*ComputeMetadata)
	if !ok && arg != nil {
		panic(fmt.Sprintf("MockProvider: expected *ComputeMetadata, got %T", arg))
	}
	return cm, args.Error(1)
}
