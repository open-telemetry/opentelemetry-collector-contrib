// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azuremonitorreceiver

import (
	"testing"

	azfake "github.com/Azure/azure-sdk-for-go/sdk/azcore/fake"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
)

var testAuthID = component.MustNewIDWithName("azure_auth", "monitor")

type testHost map[component.ID]component.Component

func (h testHost) GetExtensions() map[component.ID]component.Component {
	return h
}

type nopExtension struct {
	component.StartFunc
	component.ShutdownFunc
}

type testCredential struct {
	nopExtension
	azfake.TokenCredential
}

func newTestHost() testHost {
	return testHost{testAuthID: &testCredential{}}
}

func TestLoadCredentials(t *testing.T) {
	auth := &AuthConfig{AuthenticatorID: testAuthID}
	for _, tt := range []struct {
		name string
		auth *AuthConfig
		host testHost
		want string
	}{
		{"missing auth", nil, newTestHost(), "auth.authenticator"},
		{"missing authenticator", &AuthConfig{}, newTestHost(), "auth.authenticator"},
		{"unregistered", auth, testHost{}, `extension "azure_auth/monitor" not found; enable it in service.extensions`},
		{"wrong type", auth, testHost{testAuthID: nopExtension{}}, `extension "azure_auth/monitor" does not implement azcore.TokenCredential`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cred, err := tt.auth.loadCredentials(tt.host)
			require.ErrorContains(t, err, tt.want)
			require.Nil(t, cred)
		})
	}
}
