// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oraclecloud // import "github.com/open-telemetry/opentelemetry-collector-contrib/internal/metadataproviders/oraclecloud"

import (
	"context"
	"fmt"

	"github.com/stretchr/testify/mock"
)

// MockProvider implements the Provider interface for test purposes.
type MockProvider struct {
	mock.Mock
}

// Metadata mocks the retrieval of OracleCloud instance metadata.
func (m *MockProvider) Metadata(_ context.Context) (*ComputeMetadata, error) {
	args := m.MethodCalled("Metadata")
	arg := args.Get(0)
	// Extract the mocked ComputeMetadata (if set) from method arguments.
	cm, ok := arg.(*ComputeMetadata)
	if !ok && arg != nil {
		panic(fmt.Sprintf("MockProvider: expected *ComputeMetadata, got %T", arg))
	}
	return cm, args.Error(1)
}
