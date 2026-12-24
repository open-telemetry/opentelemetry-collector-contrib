// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azuremonitorreceiver"

import (
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"go.opentelemetry.io/collector/component"
)

func (a *AuthConfig) loadCredentials(host component.Host) (azcore.TokenCredential, error) {
	if !a.isConfigured() {
		return nil, errMissingAuthenticator
	}

	authExtension, ok := host.GetExtensions()[a.AuthenticatorID]
	if !ok {
		return nil, fmt.Errorf("extension %q not found; enable it in service.extensions", a.AuthenticatorID)
	}
	credential, ok := authExtension.(azcore.TokenCredential)
	if !ok {
		return nil, fmt.Errorf("extension %q does not implement azcore.TokenCredential", a.AuthenticatorID)
	}
	return credential, nil
}
